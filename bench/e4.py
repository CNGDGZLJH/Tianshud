"""bench/e4.py：E4 容错实验的一次运行（规划书表 9.1、5.4 节）。

起一个独立的模拟服务和 tianshud（自己的 socket、数据目录、端口），用场景三的 e4 预设生成负载，
按 --fault-prob 给节点注入故障（crash、oom、hang，见 scenarios/synth/gen.py 的 fault_mix），
交给 scenarios/synth/run.py 跑完，再从 tianshud 取每个任务、每个 Agent 的状态和状态转换，算三个指标：

    success_rate   n_done / n_agents（规划书 9.3 节的任务成功率）
    recovery_s     出故障的 Agent 从「→FAILED」到监督者把它重启成「FAILED→READY」的秒数（均值、最大值）
    blast_radius   自己没被注入故障、依赖也全部 DONE，却没能 DONE 的节点个数（故障扩散到了别人身上；目标是 0）
    blocked        自己没被注入故障，但上游（直接或间接）有故障节点没能 DONE，所以一直等不到依赖的节点个数。
                   这是任务依赖决定的，不算扩散；数字大说明故障没被及时处理（比如 hang 没被发现）

输出一行 CSV：场景三 run.py 的全部列，再加 EXTRA 几列。bench/run.py 按 experiments/E4.yaml 调它。

    sudo .venv/bin/python bench/e4.py --fault-prob 0.1 --seed 1 --run 0 --header

要 root（任务带 program 字段，Agent 要建 cgroup），在 openEuler 虚拟机里跑。和别人共用一台机器时，
用 flock /root/oe-daemon.lock 包住。负责人：王浩（安南代为实现）。

三档（--arm）：tianshu 是上面这样；b0、b0r 是对照组，不起 tianshud，只起模拟服务，同一份负载交给
scenarios/b0/synth.py（LangGraph 单进程；b0r 进程异常退出后从检查点整体重试，--retries 次），输出同样的列。
--scenario swe 换成场景一（20 个修 bug 任务一起跑，故障按角色注入），见 bench/e4_swe.py。

collateral：没被注入故障、却因为别人的故障丢了进度的 Agent 个数。天枢一侧是转过 FAILED 的无故障 Agent，
B0 一侧是正在跑、被同一进程里别人的故障连带杀掉的节点次数。
"""

from __future__ import annotations

import argparse
import contextlib
import csv
import fcntl
import io
import os
import shutil
import socket
import statistics
import subprocess
import sys
import tempfile
import time
from datetime import datetime
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO / "sdk" / "python"))
sys.path.insert(0, str(REPO / "scenarios" / "synth"))

import gen  # noqa: E402

import tianshu  # noqa: E402

EXTRA = [
    "fault_prob",
    "success_rate",
    "blast_radius",
    "blocked",
    "recovered",
    "recovery_s_mean",
    "recovery_s_max",
    "collateral",
    "attempts",
]


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def parse_at(s: str) -> float:
    """RFC3339Nano → 秒。Python 3.11 的 fromisoformat 只认到微秒，先截断纳秒部分。"""
    s = s.replace("Z", "+00:00")
    if "." in s:
        head, rest = s.split(".", 1)
        frac, tz = rest[: rest.index("+")], rest[rest.index("+") :]
        s = f"{head}.{frac[:6]}{tz}"
    return datetime.fromisoformat(s).timestamp()


def recovery_times(transitions: list[dict]) -> list[float]:
    """每次「→FAILED」到紧接着的「FAILED→READY（restart）」之间的秒数。重启用尽的那次没有后者，不计。"""
    out, failed_at = [], None
    for t in transitions:
        if t["To"] == "FAILED":
            failed_at = parse_at(t["At"])
        elif t["From"] == "FAILED" and t["To"] == "READY" and failed_at is not None:
            out.append(parse_at(t["At"]) - failed_at)
            failed_at = None
    return out


def node_of(task_id: str) -> str:
    """synth 的任务 ID 是 synth-<种子>-<随机>-<节点 ID>。"""
    return task_id.split("-", 3)[3]


def measure(client: tianshu.Client, w: dict) -> dict:
    tasks = {node_of(t["id"]): t for t in client.request("GET", "/v1/tasks") or [] if t["id"].startswith("synth-")}
    faulted = {n["id"] for n in w["nodes"] if n["fault"]}
    done = {nid for nid, t in tasks.items() if t.get("state") == "DONE"}
    deps = {n["id"]: n["deps"] for n in w["nodes"]}
    lost = [nid for nid in deps if nid not in faulted and nid not in done]
    blast = sorted(nid for nid in lost if all(d in done for d in deps[nid]))
    stuck = sorted(nid for nid in lost if nid not in blast)
    rec: list[float] = []
    recovered = collateral = 0
    for a in client.request("GET", "/v1/agents") or []:
        tid = a.get("task_id") or ""
        if not tid.startswith("synth-"):
            continue
        trans = client.request("GET", f"/v1/agents/{a['id']}/transitions") or []
        if node_of(tid) not in faulted:
            collateral += any(t["To"] == "FAILED" for t in trans)
            continue
        rec += recovery_times(trans)
        recovered += tasks.get(node_of(tid), {}).get("state") == "DONE"
    return {
        "blast_radius": len(blast),
        "blast_nodes": blast,
        "blocked": len(stuck),
        "recovered": recovered,
        "recovery_s_mean": f"{statistics.mean(rec):.3f}" if rec else "",
        "recovery_s_max": f"{max(rec):.3f}" if rec else "",
        "collateral": collateral,
    }


def wait_for(check, timeout: float, what: str) -> None:
    end = time.time() + timeout
    while time.time() < end:
        if check():
            return
        time.sleep(0.2)
    raise RuntimeError(f"等 {what} 超时")


def start_mock(out: Path, procs: list, scripts: list[str] | None = None) -> int:
    """起模拟服务（--no-delay），返回端口。"""
    port = free_port()
    argv = [sys.executable, "tools/mock_llm.py", "--no-delay", "--port", str(port)]
    for s in scripts or []:
        argv += ["--script", s]
    procs.append(subprocess.Popen(argv, cwd=REPO, stdout=open(out / "mock.log", "w"), stderr=subprocess.STDOUT))
    wait_for(lambda: port_open(port), 15, "模拟服务")
    return port


def port_open(port: int) -> bool:
    with socket.socket() as s:
        return s.connect_ex(("127.0.0.1", port)) == 0


def start_daemon(
    out: Path,
    port: int,
    procs: list,
    extra_env: dict | None = None,
    workroot: Path | None = None,
    hang_timeout: int = 60,
) -> tuple[str, dict]:
    """起一个独立的 tianshud（自己的 socket、数据目录，模型后端指向 port 上的模拟服务），返回 (socket, 环境)。

    给了 workroot 时（场景一）以 configs/m1.yaml 为底：dev.yaml 里 coder、tester 的 bash 要在 L3 microVM 里跑，
    没配 L3 时「执行器未就绪」，场景一一律失败（同 bench/arm.py 的说明）；m1.yaml 用 M1 受限执行器。
    hang_timeout 写成配置的 hang_timeout_s（无进展挂死检测，0 关闭）：dev.yaml 本来是 60，m1.yaml 没开，
    两个场景统一用这里给的值。
    """
    sock = str(out / "d.sock")
    base = "m1.yaml" if workroot else "dev.yaml"
    cfg = (REPO / "configs" / base).read_text(encoding="utf-8")
    lines = []
    for line in cfg.splitlines():
        if line.startswith("socket:") or line.startswith("hang_timeout_s:"):
            continue
        if line.startswith("data_dir:"):
            line = f"data_dir: {out / 'data'}"
        elif line.startswith("m1_workroot:") and workroot:
            line = f"m1_workroot: {workroot}"
        lines.append(line.replace("127.0.0.1:8900", f"127.0.0.1:{port}"))
    lines.insert(0, f"socket: {sock}")
    lines.insert(1, f"hang_timeout_s: {hang_timeout}")
    (out / "config.yaml").write_text("\n".join(lines) + "\n", encoding="utf-8")
    env = {**os.environ, **(extra_env or {}), "TIANSHU_SOCK": sock}  # Agent 从 tianshud 的环境继承这些变量
    procs.append(
        subprocess.Popen(
            ["bin/tianshud", "-config", str(out / "config.yaml")],
            cwd=REPO,
            env=env,
            stdout=open(out / "tianshud.log", "w"),
            stderr=subprocess.STDOUT,
        )
    )
    wait_for(lambda: Path(sock).exists(), 15, "tianshud")
    return sock, env


def stop_all(procs: list) -> None:
    for p in reversed(procs):
        p.terminate()
        try:
            p.wait(10)
        except subprocess.TimeoutExpired:
            p.kill()


def workload(a) -> dict:
    cfg_w = gen.Config(**{**gen.PRESETS["e4"].__dict__, "fault_prob": a.fault_prob})
    return gen.generate(cfg_w, a.seed)


def run_b0(a) -> dict:
    """对照组：只起模拟服务，同一份负载交给 scenarios/b0/synth.py。"""
    out = Path(tempfile.mkdtemp(prefix="tianshu-e4-b0-", dir="/var/tmp"))
    procs: list[subprocess.Popen] = []
    try:
        port = start_mock(out, procs)
        wl = out / "workload.json"
        wl.write_text(gen.dumps(workload(a)), encoding="utf-8")
        argv = [sys.executable, "scenarios/b0/synth.py", "--workload", str(wl), "--backend", "mock"]
        argv += ["--base-url", f"http://127.0.0.1:{port}/v1", "--retries", str(a.retries if a.arm == "b0r" else 0)]
        argv += ["--exp", "E4", "--config", a.config or f"{a.arm}-p{a.fault_prob:g}", "--run", str(a.run)]
        argv += ["--workroot", str(out / "work"), "--header", "-v"]
        if a.timeout:
            argv += ["--timeout", str(a.timeout)]
        r = subprocess.run(argv, cwd=REPO, capture_output=True, text=True, timeout=(a.timeout or 1800) + 120)
        sys.stderr.write(r.stderr)
        if r.returncode != 0:
            raise RuntimeError(f"b0/synth.py 失败：{r.stderr[-2000:]}")
        return next(csv.DictReader(io.StringIO(r.stdout)))
    finally:
        stop_all(procs)
        if a.keep:
            print(f"记录目录 {out}", file=sys.stderr)
        else:
            shutil.rmtree(out, ignore_errors=True)


def run(a) -> dict:
    if a.scenario == "swe":
        import e4_swe

        return e4_swe.run(a)
    if a.arm != "tianshu":
        return run_b0(a)
    out = Path(tempfile.mkdtemp(prefix="tianshu-e4-", dir="/var/tmp"))
    procs: list[subprocess.Popen] = []
    try:
        port = start_mock(out, procs)
        sock, env = start_daemon(out, port, procs, hang_timeout=a.hang_timeout)
        w = workload(a)
        wl = out / "workload.json"
        wl.write_text(gen.dumps(w), encoding="utf-8")
        argv = [sys.executable, "scenarios/synth/run.py", "--workload", str(wl), "--sock", sock]
        argv += ["--exp", "E4", "--config", a.config or f"p{a.fault_prob:g}", "--run", str(a.run), "--header"]
        argv += ["--workroot", str(out / "work")]
        if a.timeout:
            argv += ["--timeout", str(a.timeout)]
        r = subprocess.run(
            argv, cwd=REPO, env=env, capture_output=True, text=True, timeout=a.timeout + 120 if a.timeout else 1800
        )
        if r.returncode != 0:
            raise RuntimeError(f"synth/run.py 失败：{r.stderr[-2000:]}")
        row = next(csv.DictReader(io.StringIO(r.stdout)))
        m = measure(tianshu.Client(sock, agent_id=""), w)
        if m["blast_nodes"]:
            print(f"爆炸半径内的节点：{m['blast_nodes']}", file=sys.stderr)
        row.update({k: v for k, v in m.items() if k != "blast_nodes"})
        row["fault_prob"] = a.fault_prob
        n = int(row["n_agents"])
        row["success_rate"] = f"{int(row['n_done']) / n:.3f}" if n else ""
        row["attempts"] = ""
        return row
    finally:
        stop_all(procs)
        if a.keep:
            print(f"记录目录 {out}", file=sys.stderr)
        else:
            shutil.rmtree(out, ignore_errors=True)


@contextlib.contextmanager
def locked(a):
    """和别人共用机器时按次排队（锁文件路径由环境变量给，没给就不锁）：

    E4_MEASURE_LOCK 取共享锁（测延迟的实验拿独占锁，等这一次跑完就能插进来）；
    E4_DAEMON_LOCK 只在天枢一档取独占锁（同一时刻只起一个 tianshud），B0 两档不起 tianshud，不排这个队。
    """
    with contextlib.ExitStack() as st:
        for var, mode, need in (
            ("E4_MEASURE_LOCK", fcntl.LOCK_SH, True),
            ("E4_DAEMON_LOCK", fcntl.LOCK_EX, a.arm == "tianshu"),
        ):
            path = os.environ.get(var)
            if path and need:
                f = st.enter_context(open(path, "a"))  # noqa: SIM115
                fcntl.flock(f, mode)
        yield


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="E4 容错实验的一次运行")
    ap.add_argument(
        "--fault-prob", type=float, required=True, help="每个节点注入故障的概率，规划书取 0、0.05、0.1、0.2"
    )
    ap.add_argument("--arm", default="tianshu", choices=["tianshu", "b0", "b0r"], help="天枢，或对照组 B0、B0+重试")
    ap.add_argument("--scenario", default="synth", choices=["synth", "swe"], help="场景三（默认）或场景一")
    ap.add_argument("--retries", type=int, default=10, help="b0r 进程异常退出后最多整体重试几次")
    ap.add_argument("--tasks", default="", help="场景一只跑这几个任务（逗号分隔，默认全部 20 个）")
    ap.add_argument(
        "--hang-timeout", type=int, default=60, help="天枢一档的无进展挂死检测（秒，配置 hang_timeout_s），0 关闭"
    )
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--config", default="", help="写进 config 列的名字（默认 p<概率>）")
    ap.add_argument("--timeout", type=float, default=0, help="交给 synth/run.py 的超时（秒），默认按关键路径估")
    ap.add_argument("--keep", action="store_true", help="保留记录目录")
    ap.add_argument("--header", action="store_true")
    a = ap.parse_args(argv)
    with locked(a):
        row = run(a)
    if a.scenario == "swe":
        import e4_swe

        cols = [c for c in e4_swe.COLS]
        wr = csv.DictWriter(sys.stdout, fieldnames=cols, lineterminator="\n")
        if a.header:
            wr.writeheader()
        wr.writerow(row)
        return 0
    cols = list(row.keys())
    for k in EXTRA:
        if k in cols:
            cols.remove(k)
    wr = csv.DictWriter(sys.stdout, fieldnames=cols + EXTRA, lineterminator="\n")
    if a.header:
        wr.writeheader()
    wr.writerow(row)
    return 0


if __name__ == "__main__":
    sys.exit(main())
