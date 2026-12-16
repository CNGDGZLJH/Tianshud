"""bench/e3.py：E3 沙箱启动开销里 L1（bubblewrap）、Docker 两档，外加不进沙箱的对照（规划书表 9.1、第 5 章第 8 步）。

用法（openEuler，root，仓库根目录）：
    python3 bench/e3.py --config L1 [--n 20] [--raw samples.csv --seed 1]
    python3 bench/e3.py --config L0-host
    python3 bench/e3.py --config Docker      # 要 dockerd 在跑、本地已有 busybox:1.36 镜像
输出一行 JSON：{"config", "start_latency_ms", "mem_mb", "n", "status", "host"}，bench/run.py 按 JSON 读。
给了 --raw 时，把每一次的测量追加写进那个 CSV（exp,config,seed,metric,i,value），正式报告按它算中位数和 P95。

- start_latency_ms：起沙箱、在里面执行 /usr/bin/true、沙箱退出的墙钟时间，n 次取中位数。
  L1 的 bwrap 参数和工作区执行器（internal/sandbox/workspace_linux.go）一样：全部命名空间、去掉全部能力、
  清空环境、只读挂 /usr、tmpfs 的 /tmp。
- mem_mb：沙箱里跑一个空闲进程（sleep），等它起来以后，把它所在临时 cgroup 里全部进程的 VmRSS 加起来，
  n 次取中位数。和 L3 一档的口径（Firecracker 进程的 RSS）一致，都是「开着一个空闲沙箱要占多少常驻内存」。
  需要 root 建临时 cgroup；不是 root 时 mem_mb 留空。
L3 冷启动、快照恢复两档由 internal/sandbox 的 Firecracker 测试输出（见 internal/sandbox/README.md）。
负责人：王浩（安南代为实现）。
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import statistics
import subprocess
import time
import uuid
from pathlib import Path

BWRAP = [
    "/usr/bin/bwrap",
    "--unshare-all",
    "--die-with-parent",
    "--new-session",
    "--cap-drop",
    "ALL",
    "--clearenv",
    "--ro-bind",
    "/usr",
    "/usr",
    "--symlink",
    "usr/lib64",
    "/lib64",
    "--symlink",
    "usr/lib",
    "/lib",
    "--symlink",
    "usr/bin",
    "/bin",
    "--dev",
    "/dev",
    "--proc",
    "/proc",
    "--tmpfs",
    "/tmp",
    "--setenv",
    "PATH",
    "/usr/bin",
    "--remount-ro",
    "/",
    "--",
]
# Docker 一档：docker run --rm，不联网（和 L1 的 --unshare-all 一样），busybox 镜像（12.15 正式 E3 补的一档）。
# 延迟口径和 L1 相同：docker 客户端发起、容器里执行 true、容器退出并删除，墙钟时间。
DOCKER_IMAGE = "busybox:1.36"
DOCKER = ["docker", "run", "--rm", "--network", "none", "--log-driver", "none", DOCKER_IMAGE]
# 对照组也清空环境（和 L1 的 --clearenv 一样），否则继承的 LANG 会让进程多载入 locale 数据，内存不可比
CONFIGS = {"L0-host": ["/usr/bin/env", "-i", "PATH=/usr/bin"], "L1": BWRAP, "Docker": DOCKER}
# 沙箱里执行的命令：busybox 镜像里没有 /usr/bin，用 PATH 里的 applet
TRUE = {"Docker": ["true"]}
SLEEP = {"Docker": ["sleep", "30"]}
# 两档都用同样的最小环境启动。L1 的 bwrap 带 --clearenv；对照一档如果继承宿主环境（比如 LANG=zh_CN.UTF-8），
# sleep 会映射 locale 文件，常驻内存从约 1.3 MB 涨到约 7.8 MB，比进沙箱还大，口径就不一致了。
ENV = {"PATH": "/usr/bin"}


def latency_samples(prefix: list[str], n: int, cmd: list[str] | None = None) -> list[float]:
    """n 次「起沙箱、执行 true、退出」的墙钟时间（毫秒）。先空跑一次暖缓存。"""
    cmd = cmd or ["/usr/bin/true"]
    subprocess.run(prefix + cmd, check=True, env=ENV)
    samples = []
    for _ in range(n):
        t = time.perf_counter()
        subprocess.run(prefix + cmd, check=True, env=ENV)
        samples.append((time.perf_counter() - t) * 1000)
    return samples


def latency_ms(prefix: list[str], n: int) -> float:
    return statistics.median(latency_samples(prefix, n))


def rss_kb(pid: str) -> int:
    for line in Path(f"/proc/{pid}/status").read_text().splitlines():
        if line.startswith("VmRSS:"):
            return int(line.split()[1])
    return 0  # 内核线程或已退出的进程没有 VmRSS


def docker_mem_samples(n: int) -> list[float]:
    """Docker 一档开着一个空闲容器（sleep）时的常驻内存（MB）：容器 cgroup 里全部进程加上它的 containerd-shim。

    shim 是每个容器各一个的监管进程，地位和 L1 里的 bwrap 一样，算进去；dockerd、containerd 是所有容器共用的
    常驻守护进程，不算（另由 daemon_rss_mb 报）。"""
    samples = []
    for _ in range(n):
        cid = subprocess.run(
            ["docker", "run", "-d", "--rm", "--network", "none", "--log-driver", "none", DOCKER_IMAGE, "sleep", "30"],
            check=True,
            capture_output=True,
            text=True,
        ).stdout.strip()
        try:
            pid = subprocess.run(
                ["docker", "inspect", "-f", "{{.State.Pid}}", cid], check=True, capture_output=True, text=True
            ).stdout.strip()
            time.sleep(0.2)
            rel = Path(f"/proc/{pid}/cgroup").read_text().strip().split("::", 1)[1]
            pids = set((Path("/sys/fs/cgroup") / rel.lstrip("/") / "cgroup.procs").read_text().split())
            ppid = next(
                ln.split()[1] for ln in Path(f"/proc/{pid}/status").read_text().splitlines() if ln.startswith("PPid:")
            )
            pids.add(ppid)  # containerd-shim-runc-v2
            samples.append(sum(rss_kb(x) for x in pids) / 1024)
        finally:
            subprocess.run(["docker", "kill", cid], capture_output=True)
            subprocess.run(["docker", "wait", cid], capture_output=True)
    return samples


def daemon_rss_mb() -> float:
    """dockerd 和 containerd 两个共用守护进程的常驻内存之和（MB）。"""
    total = 0
    for name in ("dockerd", "containerd"):
        for x in subprocess.run(["pgrep", "-x", name], capture_output=True, text=True).stdout.split():
            total += rss_kb(x)
    return round(total / 1024, 2)


def idle_mem_mb(prefix: list[str], n: int, cgroot: Path = Path("/sys/fs/cgroup")) -> float:
    return statistics.median(idle_mem_samples(prefix, n, cgroot))


def idle_mem_samples(prefix: list[str], n: int, cgroot: Path = Path("/sys/fs/cgroup")) -> list[float]:
    """沙箱里跑一个空闲进程时，临时 cgroup 里全部进程的常驻内存之和（MB），n 次。"""
    samples = []
    for _ in range(n):
        cg = cgroot / f"tianshu-bench-e3-{uuid.uuid4().hex[:8]}"
        cg.mkdir()
        try:
            # 先进 cgroup 再 exec 沙箱，沙箱的全部进程都在组里
            p = subprocess.Popen(
                ["/bin/sh", "-c", f'echo $$ > {cg}/cgroup.procs && exec "$@"', "sh"]
                + prefix
                + ["/usr/bin/sleep", "30"],
                env=ENV,
            )
            try:
                deadline = time.monotonic() + 10
                while True:
                    pids = (cg / "cgroup.procs").read_text().split()
                    cmds = [Path(f"/proc/{x}/comm").read_text().strip() for x in pids if Path(f"/proc/{x}").exists()]
                    if "sleep" in cmds:
                        break
                    if time.monotonic() > deadline:
                        raise RuntimeError(f"沙箱里的进程没起来：{cmds}")
                    time.sleep(0.02)
                time.sleep(0.2)
                samples.append(sum(rss_kb(x) for x in (cg / "cgroup.procs").read_text().split()) / 1024)
            finally:
                p.kill()
                p.wait()
                # bwrap 带 --die-with-parent，sh 已经 exec 成 bwrap；再把组里剩下的杀掉
                for x in (cg / "cgroup.procs").read_text().split():
                    try:
                        os.kill(int(x), 9)
                    except ProcessLookupError:
                        pass
                end = time.monotonic() + 5
                while (cg / "cgroup.procs").read_text().strip() and time.monotonic() < end:
                    time.sleep(0.02)
        finally:
            cg.rmdir()
    return samples


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--config", choices=sorted(CONFIGS), required=True)
    ap.add_argument("--n", type=int, default=20, help="延迟测几次，取中位数")
    ap.add_argument("--mem-n", type=int, default=0, help="内存测几次（默认 n/4）")
    ap.add_argument("--raw", help="把每一次的测量追加写进这个 CSV")
    ap.add_argument("--seed", type=int, default=0, help="只写进 --raw 的轮次编号")
    a = ap.parse_args()
    prefix = CONFIGS[a.config]
    lat = latency_samples(prefix, a.n, TRUE.get(a.config))
    mem_n = a.mem_n or max(1, a.n // 4)
    if a.config == "Docker":
        mem = docker_mem_samples(mem_n)
    else:
        mem = idle_mem_samples(prefix, mem_n) if os.geteuid() == 0 else []
    row = {
        "config": a.config,
        "start_latency_ms": round(statistics.median(lat), 2),
        "mem_mb": round(statistics.median(mem), 2) if mem else "",
        "n": a.n,
        "status": "ok",
        "host": f"{platform.node()} {platform.release()}",
    }
    if a.config == "Docker":
        row["daemon_rss_mb"] = daemon_rss_mb()
    if a.raw:
        new = not Path(a.raw).exists()
        with open(a.raw, "a", encoding="utf-8") as fh:
            if new:
                fh.write("exp,config,seed,metric,i,value\n")
            for metric, xs in (("start_latency_ms", lat), ("mem_mb", mem)):
                for i, v in enumerate(xs):
                    fh.write(f"E3,{a.config},{a.seed},{metric},{i},{v:.4f}\n")
    print(json.dumps(row, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
