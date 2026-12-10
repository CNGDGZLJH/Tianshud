"""scenarios/synth/run.py：在天枢上跑一份场景三的合成负载，输出一行 CSV（规划书 9.1.3、9.6 节）。

步骤：
  1. 生成负载（或者用 --workload 读现成的），写进工作目录；
  2. 每个节点提交成一个任务（POST /v1/tasks）：依赖、时长估计 est、资源需求 demand 都照负载填，
     程序是 agent.py。先后由 tianshud 的调度器决定，这正是 E1 要比的；
  3. 等全部任务结束。依赖失败的任务永远起不来，算作「受阻」；超时就把还活着的 Agent kill 掉；
  4. 汇总这批 Agent 的用量，输出一行 CSV，列名照 bench/collect.py 的 COLUMNS，末尾加 EXTRA 几列。

用法：python3 scenarios/synth/run.py --preset e8 --n-agents 50 --seed 1 [--sock PATH] [--header]
tianshud 要配好模拟模型服务（不需要剧本）：python3 tools/mock_llm.py --port 8900
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import json
import os
import shutil
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(ROOT / "sdk" / "python"))
sys.path.insert(0, str(ROOT / "bench"))
sys.path.insert(0, str(HERE))

import gen  # noqa: E402
from collect import COLUMNS  # noqa: E402

import tianshu  # noqa: E402

EXTRA = [
    "n_agents",
    "n_done",
    "n_failed",
    "n_blocked",
    "faults",
    "layers",
    "fanout",
    "shared_ratio",
    "workload",
    "n_timeout",
]
POLL_S = 0.2
DONE, FAILED = "DONE", "FAILED"


def submit(client: tianshu.Client, w: dict, wl_path: Path, run_id: str, workdir: Path) -> dict[str, str]:
    """把每个节点提交成任务，返回 {节点 ID: 任务 ID}。节点按层排好，依赖总在前面提交。"""
    ids = {}
    for n in w["nodes"]:
        tid = f"{run_id}-{n['id']}"
        program = [sys.executable, str(HERE / "agent.py"), str(wl_path), n["id"]]
        if os.environ.get("TIANSHU_E1_TIMING_DIR"):
            program.append(str(time.monotonic_ns()))
        client.request(
            "POST",
            "/v1/tasks",
            {
                "id": tid,
                "role": "synth",
                "prompt": f"【合成：{n['id']}】",
                "deps": [ids[d] for d in n["deps"]],
                "est": n["est"],
                "demand": n["demand"],
                "program": program,
                "workdir": str(workdir),
            },
        )
        ids[n["id"]] = tid
    return ids


def blocked(w: dict, states: dict[str, str]) -> set[str]:
    """依赖（直接或间接）失败了的节点：它们永远等不到依赖完成。"""
    out: set[str] = set()
    for n in w["nodes"]:
        if any(states.get(d) == FAILED or d in out for d in n["deps"]):
            out.add(n["id"])
    return out


def wait_all(client: tianshu.Client, w: dict, ids: dict[str, str], timeout: float) -> dict[str, str]:
    """轮询到每个节点都结束或受阻，返回 {节点 ID: 任务状态}。"""
    deadline = time.monotonic() + timeout
    while True:
        states = {nid: client.request("GET", f"/v1/tasks/{tid}").get("state", "") for nid, tid in ids.items()}
        stuck = blocked(w, states)
        if all(s in (DONE, FAILED) or nid in stuck for nid, s in states.items()):
            return states
        if time.monotonic() > deadline:
            return states
        time.sleep(POLL_S)


def p95(xs: list[float]) -> float | str:
    if not xs:
        return ""
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(0.95 * len(xs)))]


def run(args) -> dict:
    if args.workload:
        w = json.loads(Path(args.workload).read_text(encoding="utf-8"))
    else:
        w = gen.generate(gen.config_from_args(args), args.seed)
    client = tianshu.Client(args.sock, agent_id="")
    workroot = Path(args.workroot)
    workroot.mkdir(parents=True, exist_ok=True)
    tmp = Path(tempfile.mkdtemp(prefix="synth-", dir=workroot))
    try:
        wl_path = tmp / "workload.json"
        wl_path.write_text(gen.dumps(w), encoding="utf-8")
        run_id = f"synth-{w['seed']}-{tmp.name.rsplit('-', 1)[-1]}"
        timeout = args.timeout or max(60.0, 10 * gen.stats(w)["critical_path_s"])
        t0 = time.monotonic()
        ids = submit(client, w, wl_path, run_id, tmp)
        states = wait_all(client, w, ids, timeout)
        makespan = time.monotonic() - t0
        tasks = set(ids.values())
        mine = [a for a in (client.request("GET", "/v1/agents") or []) if a.get("task_id") in tasks]
        for a in mine:
            if a.get("state") not in ("EXITED", "FAILED"):
                try:
                    client.request("POST", f"/v1/agents/{a['id']}/signal", {"signal": "kill"})
                except tianshu.TianshuError as e:
                    print(f"kill {a['id']} 失败：{e}", file=sys.stderr)

        def total(k: str) -> int:
            return sum(int((a.get("usage") or {}).get(k) or 0) for a in mine)

        # 超时还没结束的节点（挂住或还没跑完）单独计数，并按失败推算受阻的下游
        timed_out = {
            n["id"]
            for n in w["nodes"]
            if states[n["id"]] not in (DONE, FAILED) and all(states[d] == DONE for d in n["deps"])
        }
        final = {nid: (FAILED if nid in timed_out else s) for nid, s in states.items()}
        n_done = sum(1 for s in states.values() if s == DONE)
        n_failed = sum(1 for s in states.values() if s == FAILED)
        stuck = blocked(w, final)
        c = w["config"]
        return {
            "exp": args.exp,
            "config": args.config,
            "scenario": "synth",
            "seed": w["seed"],
            "run": args.run,
            "makespan_s": f"{makespan:.2f}",
            "tokens_prompt": total("prompt_tokens"),
            "tokens_cached": total("cached_tokens"),
            "tokens_output": total("output_tokens"),
            "cost_cny": "",  # 合成负载只打模拟服务，不计费
            "success": int(n_done == len(states)),
            "oom": sum(1 for a in mine if a.get("exit_reason") == "oom"),
            "restarts": sum(int(a.get("restarts") or 0) for a in mine),
            "p95_latency_ms": "",  # 每次调用的延迟要从网关或 /v1/events 取，还没接
            "n_agents": len(states),
            "n_done": n_done,
            "n_failed": n_failed,
            "n_blocked": len(stuck - {nid for nid, s in final.items() if s in (DONE, FAILED)}),
            "faults": sum(1 for n in w["nodes"] if n["fault"]),
            "layers": c["layers"],
            "fanout": c["fanout"],
            "shared_ratio": c["shared_ratio"],
            "workload": gen.digest(w),
            "n_timeout": len(timed_out),
        }
    finally:
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


def parse(argv=None):
    ap = argparse.ArgumentParser(description="在天枢上跑一份场景三的合成负载")
    gen.add_config_args(ap)
    ap.add_argument("--workload", help="用现成的负载文件（gen.py -o 生成的），不再按参数生成")
    ap.add_argument(
        "--sock", default=None, help="tianshud 的 socket（默认 TIANSHU_SOCK 或 /run/tianshu/tianshud.sock）"
    )
    ap.add_argument("--exp", default="synth")
    ap.add_argument("--config", default="B1")
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--timeout", type=float, default=0, help="最长等多少秒（默认关键路径估计的 10 倍，至少 60）")
    ap.add_argument("--workroot", default=str(Path(tempfile.gettempdir()) / "tianshu-synth"))
    ap.add_argument("--keep", action="store_true", help="保留工作目录（负载文件在里面）")
    ap.add_argument("--header", action="store_true", help="先输出表头")
    return ap.parse_args(argv)


def main(argv=None, out=None) -> int:
    args = parse(argv)
    row = run(args)
    wr = csv.DictWriter(out or sys.stdout, fieldnames=COLUMNS + EXTRA, lineterminator="\n")
    if args.header:
        wr.writeheader()
    wr.writerow(row)
    return 0


if __name__ == "__main__":
    sys.exit(main())
