"""scenarios/b0/synth.py：场景三的 B0——整份 DAG 用 LangGraph 编排，在一个进程里跑（规划书 9.2 节，实验 E4）。

和天枢版（scenarios/synth/agent.py、run.py）逐条对应：
  - 负载同一份（gen.py 生成，或 --workload 读现成的），每个节点做的事完全一样：系统前缀（共用部分加自己的部分）、
    每一步追加一段新输入、调一次模型（直连同一个模拟服务）、做一次工具动作（CPU、内存、睡眠）；
  - 故障注入直接调用 agent.py 的 fault_due、inject：同样的故障类型、同样的步、同样「只在第一次运行注入」，
    次数同样记在工作目录的计数文件里；
  - DAG 的依赖照负载连成 LangGraph 的边（几个依赖就是 add_edge([依赖…], 节点)，等全部依赖完成）。
不同之处正是 E4 要量的：B0 没有天枢的监督树，所有 Agent 是同一个进程里的 LangGraph 节点（框架默认做法），
一个节点崩溃或被 OOM 杀掉，整个进程连同同一时刻在跑的其他节点一起没了。

两档（--retries）：
  - 0（B0）：框架默认，进程死了就结束；
  - N>0（B0+重试）：LangGraph 常见的容错做法——编译图时带检查点（每完成一个节点就落盘，durability="sync"），
    进程异常退出后外层把整个应用重新拉起，从最近的检查点接着跑（同一超步里已完成的节点不重跑），最多 N 次。
    LangGraph 自带的 SqliteSaver 是单独的包（langgraph-checkpoint-sqlite），这里没有装，
    用 FileSaver（InMemorySaver 每次写入后整体落盘到一个 pickle 文件）代替，语义相同。
卡死（hang）两档都发现不了：LangGraph 默认不设超步超时，节点卡住，同一超步和后面的节点都等着，直到外层超时。

一次运行输出一行 CSV，列和 bench/e4.py 一样（场景三 run.py 的列加 E4 的几列），config 列默认 B0 或 B0R。

用法：python3 scenarios/b0/synth.py --workload w.json --base-url http://127.0.0.1:8900/v1 [--retries 10] --header
      python3 scenarios/b0/synth.py --preset e4 --fault-prob 0.1 --seed 1 ...    现场生成负载
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import json
import operator
import os
import pickle
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from typing import Annotated, TypedDict

HERE = Path(__file__).resolve().parent
SCEN = HERE.parent
ROOT = SCEN.parent
for p in (ROOT / "bench", SCEN / "synth", SCEN):
    if str(p) not in sys.path:
        sys.path.insert(0, str(p))

import agent as synth_agent  # noqa: E402  场景三天枢版的 Agent 程序，复用它的文字、工具动作和故障注入
import gen  # noqa: E402
from collect import COLUMNS  # noqa: E402

SYNTH_EXTRA = [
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
E4_EXTRA = [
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
EVENTS = "events.jsonl"
CHECKPOINT = "checkpoint.pkl"
THREAD = {"configurable": {"thread_id": "synth"}}


# ---------------------------------------------------------------- 应用进程（LangGraph 图）


class State(TypedDict, total=False):
    done: Annotated[list[str], operator.add]


class EventLog:
    """应用进程往工作目录的 events.jsonl 追加事件，一行一个，写完就 flush（进程随时可能被杀）。"""

    def __init__(self, path: Path, attempt: int):
        self.f = open(path, "a", encoding="utf-8")  # noqa: SIM115
        self.attempt = attempt
        self.lock = threading.Lock()

    def __call__(self, ev: str, **kw) -> None:
        line = json.dumps({"ev": ev, "attempt": self.attempt, "t": time.time(), **kw}, ensure_ascii=False)
        with self.lock:
            self.f.write(line + "\n")
            self.f.flush()


def make_saver(path: Path):
    from langgraph.checkpoint.memory import InMemorySaver

    class FileSaver(InMemorySaver):
        """InMemorySaver 每次写入后整体落盘；启动时从文件读回。等价于官方的 SqliteSaver（没装那个包）。"""

        def __init__(self, path: Path):
            super().__init__()
            self.path = path
            self.lock = threading.RLock()
            if path.exists():
                storage, writes, blobs = pickle.loads(path.read_bytes())
                for tid, nss in storage.items():
                    for ns, cps in nss.items():
                        self.storage[tid][ns].update(cps)
                self.writes.update(writes)
                self.blobs.update(blobs)

        def _sync(self) -> None:
            storage = {tid: {ns: dict(cps) for ns, cps in nss.items()} for tid, nss in self.storage.items()}
            data = pickle.dumps((storage, dict(self.writes), dict(self.blobs)))
            tmp = self.path.with_suffix(".tmp")
            tmp.write_bytes(data)
            os.replace(tmp, self.path)

        def put(self, *a, **kw):
            with self.lock:
                r = super().put(*a, **kw)
                self._sync()
                return r

        def put_writes(self, *a, **kw):
            with self.lock:
                super().put_writes(*a, **kw)
                self._sync()

        def get_tuple(self, *a, **kw):
            with self.lock:
                return super().get_tuple(*a, **kw)

    return FileSaver(path)


def node_fn(w: dict, node: dict, llm, log: EventLog, workdir: Path):
    """一个节点 = 天枢版 agent.py 的 main()：同样的前缀、步骤、工具动作和故障注入。"""

    def run(state: State) -> dict:
        log("start", node=node["id"])
        shared, own = synth_agent.prefix_texts(w, node)
        msgs = []
        if shared:
            msgs.append({"role": "system", "content": shared})
        if own:
            msgs.append({"role": "system", "content": own})
        fault = node.get("fault")
        for i, s in enumerate(node["steps"]):
            if fault and fault["step"] == i and synth_agent.fault_due(node["id"], w["config"], workdir):
                log("fault", node=node["id"], kind=fault["kind"])
                synth_agent.inject(fault, w["config"])  # crash、oom 让整个进程退出；hang 卡住这个线程
            msgs.append({"role": "user", "content": synth_agent.step_prompt(w, node, i)})
            reply = llm.chat(node["id"], msgs, [])
            msgs.append({"role": "assistant", "content": reply.history})
            synth_agent.do_tool(s["tool"])
        u = llm.usage.per_agent.get(node["id"], {})
        log("done", node=node["id"], prompt=u.get("prompt", 0), cached=u.get("cached", 0), output=u.get("output", 0))
        return {"done": [node["id"]]}

    return run


def build_graph(w: dict, llm, log: EventLog, workdir: Path, saver=None):
    from langgraph.graph import END, START, StateGraph

    g = StateGraph(State)
    children = {n["id"]: 0 for n in w["nodes"]}
    for n in w["nodes"]:
        g.add_node(n["id"], node_fn(w, n, llm, log, workdir))
        for d in n["deps"]:
            children[d] += 1
    for n in w["nodes"]:
        if not n["deps"]:
            g.add_edge(START, n["id"])
        elif len(n["deps"]) == 1:
            g.add_edge(n["deps"][0], n["id"])
        else:
            g.add_edge(list(n["deps"]), n["id"])  # 等全部依赖完成
        if not children[n["id"]]:
            g.add_edge(n["id"], END)
    return g.compile(checkpointer=saver)


def app_main(a) -> int:
    """应用进程：跑一遍图（--resume 时从检查点接着跑）。正常跑完退出码 0。"""
    from b0.llm import LLM, Backend, Usage

    workdir = Path(a.workdir)
    w = json.loads((workdir / "workload.json").read_text(encoding="utf-8"))
    backend = Backend.from_config(a.backend)
    if a.base_url:
        backend.base_url = a.base_url
    llm = LLM(backend, Usage())
    log = EventLog(workdir / EVENTS, a.attempt)
    saver = make_saver(workdir / CHECKPOINT) if a.checkpoint else None
    graph = build_graph(w, llm, log, workdir, saver)
    log("resume" if a.attempt else "begin")
    limit = 4 * len(w["nodes"]) + 10
    if a.attempt and saver is not None:
        graph.invoke(None, {**THREAD, "recursion_limit": limit}, durability="sync")
    elif saver is not None:
        graph.invoke({"done": []}, {**THREAD, "recursion_limit": limit}, durability="sync")
    else:
        graph.invoke({"done": []}, {"recursion_limit": limit})
    log("finish")
    return 0


# ---------------------------------------------------------------- 驱动（外层：起应用、重试、算指标）


def read_events(path: Path) -> list[dict]:
    if not path.exists():
        return []
    out = []
    for line in path.read_text(encoding="utf-8").splitlines():
        try:
            out.append(json.loads(line))
        except ValueError:
            pass  # 进程被杀时最后一行可能没写完
    return out


def measure(w: dict, events: list[dict], deaths: list[dict]) -> dict:
    """和 bench/e4.py 的 measure 同口径；另算 collateral 和恢复时间。

    deaths：应用进程每次异常退出的 {"attempt", "t"}（驱动看到它退出的时刻）。
    recovery_s：从进程退出到外层重新拉起的应用从检查点接着跑（resume 事件）的秒数，对应天枢的 FAILED→READY。
    collateral：没被注入故障、正在跑却被别人的故障连带杀掉的节点次数（天枢一侧对应「没注入故障却转过 FAILED」）。
    """
    faulted = {n["id"] for n in w["nodes"] if n["fault"]}
    deps = {n["id"]: n["deps"] for n in w["nodes"]}
    done = {e["node"] for e in events if e["ev"] == "done"}
    lost = [nid for nid in deps if nid not in faulted and nid not in done]
    blast = sorted(nid for nid in lost if all(d in done for d in deps[nid]))
    stuck = sorted(nid for nid in lost if nid not in blast)
    dead_attempts = {d["attempt"] for d in deaths}
    collateral = 0
    for att in dead_attempts:
        started = {e["node"] for e in events if e["ev"] == "start" and e["attempt"] == att}
        finished = {e["node"] for e in events if e["ev"] == "done" and e["attempt"] == att}
        collateral += len(started - finished - faulted)
    resumes = {e["attempt"]: e["t"] for e in events if e["ev"] == "resume"}
    rec = [resumes[d["attempt"] + 1] - d["t"] for d in deaths if d["attempt"] + 1 in resumes]
    return {
        "done": done,
        "blast_radius": len(blast),
        "blast_nodes": blast,
        "blocked": len(stuck),
        "recovered": len(faulted & done),
        "recovery_s_mean": f"{statistics.mean(rec):.3f}" if rec else "",
        "recovery_s_max": f"{max(rec):.3f}" if rec else "",
        "collateral": collateral,
    }


def kill_group(p: subprocess.Popen) -> None:
    try:
        os.killpg(p.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    p.wait()


def drive(a, w: dict, workdir: Path) -> dict:
    """起应用进程，异常退出且还有重试次数就重新拉起（从检查点接着跑），直到跑完、用完次数或超时。"""
    (workdir / "workload.json").write_text(gen.dumps(w), encoding="utf-8")
    timeout = a.timeout or max(60.0, 10 * gen.stats(w)["critical_path_s"])
    deadline = time.monotonic() + timeout
    t0 = time.monotonic()
    deaths: list[dict] = []
    attempt, timed_out, oom = 0, False, 0
    while True:
        argv = [sys.executable, str(Path(__file__).resolve()), "--app", "--workdir", str(workdir)]
        argv += ["--attempt", str(attempt), "--backend", a.backend]
        if a.base_url:
            argv += ["--base-url", a.base_url]
        if a.retries > 0:
            argv.append("--checkpoint")
        with open(workdir / f"app-{attempt}.log", "w") as logf:
            p = subprocess.Popen(argv, cwd=workdir, stdout=logf, stderr=subprocess.STDOUT, start_new_session=True)
            try:
                rc = p.wait(max(0.1, deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                kill_group(p)
                timed_out = True
                break
        if rc == 0:
            break
        deaths.append({"attempt": attempt, "t": time.time(), "rc": rc})
        oom += rc == -signal.SIGKILL  # 宿主机的 OOM killer 杀掉整个进程（B0 没有内存配额，一般碰不到）
        if attempt >= a.retries or time.monotonic() >= deadline:
            break
        attempt += 1
    makespan = time.monotonic() - t0
    events = read_events(workdir / EVENTS)
    m = measure(w, events, deaths)
    if m["blast_nodes"] and a.verbose:
        print(f"爆炸半径内的节点：{m['blast_nodes']}", file=sys.stderr)
    n = len(w["nodes"])
    n_done = len(m["done"])
    toks = {}
    for k in ("prompt", "cached", "output"):  # 每个节点取它最后一次完成时的用量
        last = {e["node"]: e.get(k, 0) for e in events if e["ev"] == "done"}
        toks[k] = sum(last.values())
    c = w["config"]
    faulted = {nd["id"] for nd in w["nodes"] if nd["fault"]}
    not_done = [nid for nid in (nd["id"] for nd in w["nodes"]) if nid not in m["done"]]
    return {
        "exp": a.exp,
        "config": a.config or ("B0R" if a.retries else "B0"),
        "scenario": "synth",
        "seed": w["seed"],
        "run": a.run,
        "makespan_s": f"{makespan:.2f}",
        "tokens_prompt": toks["prompt"],
        "tokens_cached": toks["cached"],
        "tokens_output": toks["output"],
        "cost_cny": "",
        "success": int(n_done == n),
        "oom": oom,
        "restarts": len(deaths) if a.retries else 0,
        "p95_latency_ms": "",
        "n_agents": n,
        "n_done": n_done,
        "n_failed": len([nid for nid in not_done if nid in faulted]) + m["blast_radius"],
        "n_blocked": m["blocked"],
        "faults": len(faulted),
        "layers": c["layers"],
        "fanout": c["fanout"],
        "shared_ratio": c["shared_ratio"],
        "workload": gen.digest(w),
        "n_timeout": int(timed_out),
        "fault_prob": c["fault_prob"],
        "success_rate": f"{n_done / n:.3f}" if n else "",
        "blast_radius": m["blast_radius"],
        "blocked": m["blocked"],
        "recovered": m["recovered"],
        "recovery_s_mean": m["recovery_s_mean"],
        "recovery_s_max": m["recovery_s_max"],
        "collateral": m["collateral"],
        "attempts": attempt + 1,
    }


def run(a) -> dict:
    if a.workload:
        w = json.loads(Path(a.workload).read_text(encoding="utf-8"))
    else:
        w = gen.generate(gen.config_from_args(a), a.seed)
    workroot = Path(a.workroot)
    workroot.mkdir(parents=True, exist_ok=True)
    workdir = Path(tempfile.mkdtemp(prefix="b0-synth-", dir=workroot))
    try:
        return drive(a, w, workdir)
    finally:
        if a.keep:
            print(f"工作目录 {workdir}", file=sys.stderr)
        else:
            shutil.rmtree(workdir, ignore_errors=True)


def parse(argv=None):
    ap = argparse.ArgumentParser(description="场景三的 B0：LangGraph 单进程跑一份合成负载")
    gen.add_config_args(ap)
    ap.add_argument("--workload", help="用现成的负载文件，不再按参数生成")
    ap.add_argument("--backend", default="mock", help="configs/dev.yaml 里的后端名")
    ap.add_argument("--base-url", default="", help="覆盖后端地址")
    ap.add_argument("--retries", type=int, default=0, help="进程异常退出后整体重试几次（从检查点接着跑），0 = 不重试")
    ap.add_argument("--exp", default="synth")
    ap.add_argument("--config", default="", help="写进 config 列（默认 B0，--retries>0 时 B0R）")
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--timeout", type=float, default=0, help="最长跑多少秒（默认关键路径估计的 10 倍，至少 60）")
    ap.add_argument("--workroot", default=str(Path(tempfile.gettempdir()) / "tianshu-b0"))
    ap.add_argument("--keep", action="store_true", help="保留工作目录（事件、检查点、应用日志）")
    ap.add_argument("--header", action="store_true")
    ap.add_argument("-v", "--verbose", action="store_true")
    # 下面是驱动拉起应用进程时用的
    ap.add_argument("--app", action="store_true", help=argparse.SUPPRESS)
    ap.add_argument("--workdir", help=argparse.SUPPRESS)
    ap.add_argument("--attempt", type=int, default=0, help=argparse.SUPPRESS)
    ap.add_argument("--checkpoint", action="store_true", help=argparse.SUPPRESS)
    return ap.parse_args(argv)


COLS = COLUMNS + SYNTH_EXTRA + E4_EXTRA


def main(argv=None, out=None) -> int:
    a = parse(argv)
    if a.app:
        return app_main(a)
    row = run(a)
    wr = csv.DictWriter(out or sys.stdout, fieldnames=COLS, lineterminator="\n")
    if a.header:
        wr.writeheader()
    wr.writerow(row)
    return 0


if __name__ == "__main__":
    sys.exit(main())
