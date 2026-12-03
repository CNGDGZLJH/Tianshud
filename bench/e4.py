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

B0（框架原生，没有监督和隔离）对比还没做：场景三没有 B0 版本，现在只有天枢这一档。
"""

from __future__ import annotations

import argparse
import csv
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

EXTRA = ["fault_prob", "success_rate", "blast_radius", "blocked", "recovered", "recovery_s_mean", "recovery_s_max"]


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
    recovered = 0
    for a in client.request("GET", "/v1/agents") or []:
        tid = a.get("task_id") or ""
        if not tid.startswith("synth-") or node_of(tid) not in faulted:
            continue
        rec += recovery_times(client.request("GET", f"/v1/agents/{a['id']}/transitions") or [])
        recovered += tasks.get(node_of(tid), {}).get("state") == "DONE"
    return {
        "blast_radius": len(blast),
        "blast_nodes": blast,
        "blocked": len(stuck),
        "recovered": recovered,
        "recovery_s_mean": f"{statistics.mean(rec):.3f}" if rec else "",
        "recovery_s_max": f"{max(rec):.3f}" if rec else "",
    }


def wait_for(check, timeout: float, what: str) -> None:
    end = time.time() + timeout
    while time.time() < end:
        if check():
            return
        time.sleep(0.2)
    raise RuntimeError(f"等 {what} 超时")


def run(a) -> dict:
    out = Path(tempfile.mkdtemp(prefix="tianshu-e4-", dir="/var/tmp"))
    sock = str(out / "d.sock")
    port = free_port()
    procs: list[subprocess.Popen] = []
    try:
        cfg = (REPO / "configs" / "dev.yaml").read_text(encoding="utf-8")
        lines = []
        for line in cfg.splitlines():
            if line.startswith("socket:"):
                line = f"socket: {sock}"
            elif line.startswith("data_dir:"):
                line = f"data_dir: {out / 'data'}"
            lines.append(line.replace("127.0.0.1:8900", f"127.0.0.1:{port}"))
        (out / "config.yaml").write_text("\n".join(lines) + "\n", encoding="utf-8")
        env = {**os.environ, "TIANSHU_SOCK": sock}  # Agent 从 tianshud 的环境继承 socket 路径
        procs.append(
            subprocess.Popen(
                [sys.executable, "tools/mock_llm.py", "--no-delay", "--port", str(port)],
                cwd=REPO,
                stdout=open(out / "mock.log", "w"),
                stderr=subprocess.STDOUT,
            )
        )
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
        cfg_w = gen.Config(**{**gen.PRESETS["e4"].__dict__, "fault_prob": a.fault_prob})
        w = gen.generate(cfg_w, a.seed)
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
        return row
    finally:
        for p in reversed(procs):
            p.terminate()
            try:
                p.wait(10)
            except subprocess.TimeoutExpired:
                p.kill()
        if a.keep:
            print(f"记录目录 {out}", file=sys.stderr)
        else:
            shutil.rmtree(out, ignore_errors=True)


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="E4 容错实验的一次运行")
    ap.add_argument(
        "--fault-prob", type=float, required=True, help="每个节点注入故障的概率，规划书取 0、0.05、0.1、0.2"
    )
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--config", default="", help="写进 config 列的名字（默认 p<概率>）")
    ap.add_argument("--timeout", type=float, default=0, help="交给 synth/run.py 的超时（秒），默认按关键路径估")
    ap.add_argument("--keep", action="store_true", help="保留记录目录")
    ap.add_argument("--header", action="store_true")
    a = ap.parse_args(argv)
    row = run(a)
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
