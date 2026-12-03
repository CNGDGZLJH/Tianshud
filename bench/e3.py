"""bench/e3.py：E3 沙箱启动开销里 L1（bubblewrap）一档，外加不进沙箱的对照（规划书表 9.1、第 5 章第 8 步）。

用法（openEuler，root，仓库根目录）：
    python3 bench/e3.py --config L1 [--n 20]
    python3 bench/e3.py --config L0-host
输出一行 JSON：{"config", "start_latency_ms", "mem_mb", "n", "status", "host"}，bench/run.py 按 JSON 读。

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
# 对照组也清空环境（和 L1 的 --clearenv 一样），否则继承的 LANG 会让进程多载入 locale 数据，内存不可比
CONFIGS = {"L0-host": ["/usr/bin/env", "-i", "PATH=/usr/bin"], "L1": BWRAP}
# 两档都用同样的最小环境启动。L1 的 bwrap 带 --clearenv；对照一档如果继承宿主环境（比如 LANG=zh_CN.UTF-8），
# sleep 会映射 locale 文件，常驻内存从约 1.3 MB 涨到约 7.8 MB，比进沙箱还大，口径就不一致了。
ENV = {"PATH": "/usr/bin"}


def latency_ms(prefix: list[str], n: int) -> float:
    """n 次「起沙箱、执行 true、退出」的墙钟时间中位数（毫秒）。先空跑一次暖缓存。"""
    subprocess.run(prefix + ["/usr/bin/true"], check=True, env=ENV)
    samples = []
    for _ in range(n):
        t = time.perf_counter()
        subprocess.run(prefix + ["/usr/bin/true"], check=True, env=ENV)
        samples.append((time.perf_counter() - t) * 1000)
    return statistics.median(samples)


def rss_kb(pid: str) -> int:
    for line in Path(f"/proc/{pid}/status").read_text().splitlines():
        if line.startswith("VmRSS:"):
            return int(line.split()[1])
    return 0  # 内核线程或已退出的进程没有 VmRSS


def idle_mem_mb(prefix: list[str], n: int, cgroot: Path = Path("/sys/fs/cgroup")) -> float:
    """沙箱里跑一个空闲进程时，临时 cgroup 里全部进程的常驻内存之和（MB），n 次取中位数。"""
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
    return statistics.median(samples)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--config", choices=sorted(CONFIGS), required=True)
    ap.add_argument("--n", type=int, default=20, help="每项测几次，取中位数")
    a = ap.parse_args()
    prefix = CONFIGS[a.config]
    row = {
        "config": a.config,
        "start_latency_ms": round(latency_ms(prefix, a.n), 2),
        "mem_mb": round(idle_mem_mb(prefix, max(1, a.n // 4)), 2) if os.geteuid() == 0 else "",
        "n": a.n,
        "status": "ok",
        "host": f"{platform.node()} {platform.release()}",
    }
    print(json.dumps(row, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
