"""scenarios/b0/data.py：场景二（并行数据分析，规划书 9.1.2 节）的 B0——LangGraph 的 map-reduce 写法。

    START → coordinator ──Send × N──▶ analyst（并行）──▶ reporter → END

  - 角色说明、工具表从 scenarios/data/roles.py 导入，天枢版用同一份；
  - 数据说明（datasets/<数据集>.md）在 B0 里复制进每个 Agent 的历史（N 个 Analyst 就是 N 份），
    天枢版作为共享段只存一份；放在系统说明之后、具体问题之前，前缀相同的部分后端的前缀缓存照样能命中，
    不故意把 B0 写差；
  - Analyst 的并发上限 = --max-concurrency（默认 5，和场景规定的最多 5 个 Analyst 一致），
    同时受后端 max_inflight 限制，和天枢网关一样；
  - 判分：报告里能找到 task.json 里每一个标准答案数字（scenarios/data/check.py）。

用法：python3 scenarios/b0/data.py --task data-001 [--backend mock] [--base-url URL] [--header] [--keep]
用模拟服务跑时，加载 tools/scripts/data_*.json。
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import json
import operator
import shutil
import sys
import tempfile
import threading
import time
from pathlib import Path
from typing import Annotated, TypedDict

HERE = Path(__file__).resolve().parent
SCEN = HERE.parent
ROOT = SCEN.parent
DATA = SCEN / "data"
for p in (ROOT / "bench", DATA, SCEN):
    if str(p) not in sys.path:
        sys.path.insert(0, str(p))

from check import check_report  # noqa: E402
from collect import COLUMNS  # noqa: E402
from langgraph.graph import END, START, StateGraph  # noqa: E402
from langgraph.types import Send  # noqa: E402
from msgcount import measure  # noqa: E402
from roles import (  # noqa: E402
    MAX_STEPS,
    NO_RESULT,
    ROLE_PROMPTS,
    ROLE_TOOLS,
    parse_subquestions,
    question_text,
    sub_tag,
    task_tag,
)

from b0.agent import Agent, Mail, StepLimitError  # noqa: E402
from b0.hosttools import ToolError  # noqa: E402
from b0.llm import LLM, Backend, DeadlineError, Usage  # noqa: E402

EXTRA = ["task", "n_agents", "msg_bytes", "msg_tokens"]


class State(TypedDict, total=False):
    subs: list[str]
    findings: Annotated[list[dict], operator.add]  # 各 Analyst 的结论，并行写入后合并
    report: str


class AnalystInput(TypedDict):
    k: int
    sub: str


class Team:
    def __init__(self, task: dict, llm: LLM, workdir: Path, data_desc: str):
        self.task = task
        self.tag = task_tag(task["id"])
        self.llm = llm
        self.workdir = workdir
        self.data_desc = data_desc
        self.n_agents = 0
        self.msg_bytes = 0
        self.msg_tokens = 0
        self.lock = threading.Lock()  # Analyst 在几个线程里并行跑

    def new_agent(self, role: str, name: str) -> Agent:
        with self.lock:
            self.n_agents += 1
        return Agent(f"{name}-{self.task['id']}", role, ROLE_PROMPTS[role], self.llm, self.workdir, ROLE_TOOLS[role])

    def coordinator(self, state: State) -> dict:
        me = self.new_agent("coordinator", "coordinator")
        me.add("user", self.data_desc)
        me.add("user", question_text(self.task))
        text, _ = me.think(ROLE_TOOLS["coordinator"], MAX_STEPS)
        subs = parse_subquestions(text)
        if not subs:
            raise RuntimeError(f"Coordinator 没有给出子问题：{text[:200]!r}")
        return {"subs": subs}

    def fan_out(self, state: State) -> list[Send]:
        sends = []
        for k, sub in enumerate(state["subs"], 1):
            # Coordinator → Analyst 的派活消息：数据说明整段复制 + 子问题。这条 Mail 只用来计字节（E5），
            # 不真的投递：Analyst 的历史在 analyst() 里自己加数据说明。改数据说明的放法时两处要一起改。
            mail = Mail(
                f"analyst-{k}", f"{self.tag}{sub_tag(k)}\n子问题：{sub}", [{"role": "user", "content": self.data_desc}]
            )
            self.msg_bytes += mail.nbytes()
            self.msg_tokens += mail.ntokens()
            sends.append(Send("analyst", {"k": k, "sub": sub}))
        return sends

    def analyst(self, inp: AnalystInput) -> dict:
        me = self.new_agent("analyst", f"analyst-{inp['k']}")
        me.add("user", self.data_desc)
        me.add("user", f"{self.tag}{sub_tag(inp['k'])}\n子问题：{inp['sub']}")
        try:
            text, _ = me.think(ROLE_TOOLS["analyst"], MAX_STEPS)
        except StepLimitError:  # 和天枢版一样：步数用完照样交结论，Reporter 收尾
            text = NO_RESULT.format(MAX_STEPS)
        return {"findings": [{"k": inp["k"], "sub": inp["sub"], "text": text}]}

    def reporter(self, state: State) -> dict:
        me = self.new_agent("reporter", "reporter")
        me.add("user", question_text(self.task))
        for f in sorted(state.get("findings") or [], key=lambda f: f["k"]):
            m = me.add("user", f"子问题 {f['k']}：{f['sub']}\n{f['text']}")
            b, t = measure(m["content"])  # Analyst → Reporter 的结论
            self.msg_bytes += b
            self.msg_tokens += t
        report, _ = me.think(ROLE_TOOLS["reporter"], MAX_STEPS)
        return {"report": report}

    def graph(self):
        g = StateGraph(State)
        g.add_node("coordinator", self.coordinator)
        g.add_node("analyst", self.analyst)
        g.add_node("reporter", self.reporter)
        g.add_edge(START, "coordinator")
        g.add_conditional_edges("coordinator", self.fan_out, ["analyst"])
        g.add_edge("analyst", "reporter")
        g.add_edge("reporter", END)
        return g.compile()


def prepare(task: dict, work: Path) -> str:
    """把数据文件放进工作目录，返回数据说明。"""
    work.mkdir(parents=True)
    ds = DATA / "datasets"
    shutil.copy(ds / f"{task['dataset']}.csv", work / f"{task['dataset']}.csv")
    return (ds / f"{task['dataset']}.md").read_text(encoding="utf-8")


def run(args, usage: Usage | None = None) -> dict:
    task = json.loads((DATA / "tasks" / args.task / "task.json").read_text(encoding="utf-8"))
    timeout = args.timeout or task["timeout_s"]
    backend = Backend.from_config(args.backend)
    if args.base_url:
        backend.base_url = args.base_url
    if getattr(args, "max_inflight", 0):
        backend.max_inflight = args.max_inflight
    workroot = Path(args.workroot)
    workroot.mkdir(parents=True, exist_ok=True)
    tmp = Path(tempfile.mkdtemp(prefix=f"b0-{task['id']}-", dir=workroot))
    usage = usage or Usage()
    try:
        desc = prepare(task, tmp / "work")
        t0 = time.monotonic()
        llm = LLM(backend, usage, deadline=t0 + timeout)
        team = Team(task, llm, tmp / "work", desc)
        report = ""
        try:
            final = team.graph().invoke({}, {"max_concurrency": args.max_concurrency})
            report = final.get("report") or ""
        except (DeadlineError, RuntimeError, ToolError) as e:
            print(f"B0 {task['id']} 没有跑完：{e}", file=sys.stderr)
        makespan = time.monotonic() - t0
        ok, missing = check_report(report, task["expected"])
        if args.verbose:
            print(f"B0 {task['id']}：报告{'答全了' if ok else '缺 ' + str(len(missing)) + ' 个数字'}", file=sys.stderr)
        if args.keep:
            (tmp / "report.md").write_text(report, encoding="utf-8")
        p95 = usage.p95_ms()
        return {
            "exp": args.exp,
            "config": args.config,
            "scenario": "data",
            "seed": args.seed,
            "run": args.run,
            "makespan_s": f"{makespan:.2f}",
            "tokens_prompt": usage.total("prompt"),
            "tokens_cached": usage.total("cached"),
            "tokens_output": usage.total("output"),
            "cost_cny": "",
            "success": int(ok),
            "oom": 0,
            "restarts": 0,
            "p95_latency_ms": f"{p95:.1f}" if p95 is not None else "",
            "task": task["id"],
            "n_agents": team.n_agents,
            "msg_bytes": team.msg_bytes,
            "msg_tokens": team.msg_tokens,
        }
    finally:
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


def parse(argv=None):
    ap = argparse.ArgumentParser(description="用 LangGraph 跑场景二的一个任务（B0 对照组）")
    ap.add_argument("--task", required=True, help="scenarios/data/tasks/ 下的任务 ID")
    ap.add_argument("--backend", default="", help="configs/dev.yaml 里的后端名（默认 gateway.default）")
    ap.add_argument("--base-url", default="", help="覆盖后端地址")
    ap.add_argument("--max-inflight", type=int, default=0, help="覆盖后端的并发上限（E2 让 B0 和天枢网关一样）")
    ap.add_argument("--max-concurrency", type=int, default=5, help="同时跑几个 Analyst")
    ap.add_argument("--exp", default="data")
    ap.add_argument("--config", default="B0")
    ap.add_argument("--seed", type=int, default=0)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--timeout", type=float, default=0, help="最长跑多少秒（默认 task.json 的 timeout_s）")
    ap.add_argument("--workroot", default=str(Path(tempfile.gettempdir()) / "tianshu-b0"))
    ap.add_argument("--keep", action="store_true", help="保留工作目录和报告")
    ap.add_argument("--header", action="store_true", help="先输出表头")
    ap.add_argument("-v", "--verbose", action="store_true", help="在标准错误上打印结论")
    return ap.parse_args(argv)


def main(argv=None, out=None) -> int:
    args = parse(argv)
    row = run(args)
    w = csv.DictWriter(out or sys.stdout, fieldnames=COLUMNS + EXTRA, lineterminator="\n")
    if args.header:
        w.writeheader()
    w.writerow(row)
    return 0


if __name__ == "__main__":
    sys.exit(main())
