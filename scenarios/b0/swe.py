"""scenarios/b0/swe.py：场景一的 B0——四个角色用 LangGraph 编排，输出和天枢版 run.py 同格式的一行 CSV。

和天枢版（scenarios/swe/agents/*.py）逐条对应：
  - 角色说明、工具表、MAX_STEPS、MAX_ROUNDS 直接从 scenarios/swe/agents/common.py 导入，一字不差；
  - 流程一样：Planner 定位并写计划 → Coder 改代码、git diff 取补丁 → Tester 写测试跑测试 →
    Reviewer 审查，打回就回到 Coder，超过 MAX_ROUNDS 次放弃；
  - 交接内容一样：天枢版消息里带的段句柄（issue、计划、补丁、测试输出、审查意见），
    这里换成这些内容的完整副本（框架默认做法），记进 msg_bytes 列（实验 E5）。
  - 准备工作目录和隐藏测试判定直接复用 scenarios/swe/run.py、validate.py。
不同之处只有执行环境：模型直连后端，工具在宿主机上直接跑，没有天枢的任何机制。

用法：python3 scenarios/b0/swe.py --task humanize-001 [--backend mock] [--base-url URL] [--header] [--keep]
用模拟服务跑时，先起 tools/mock_llm.py 并加载 tools/scripts/swe_*.json（同天枢版）。
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import importlib.util
import json
import shutil
import sys
import tempfile
import time
from pathlib import Path
from typing import TypedDict

HERE = Path(__file__).resolve().parent
SCEN = HERE.parent
ROOT = SCEN.parent
SWE = SCEN / "swe"
for p in (ROOT / "bench", SWE / "agents", SWE, SCEN):
    if str(p) not in sys.path:
        sys.path.insert(0, str(p))

from collect import COLUMNS  # noqa: E402
from common import MAX_ROUNDS, MAX_STEPS, ROLE_PROMPTS, ROLE_TOOLS, task_tag  # noqa: E402
from langgraph.graph import END, START, StateGraph  # noqa: E402
from validate import run_hidden_test  # noqa: E402

from b0.agent import Agent, Mail  # noqa: E402
from b0.hosttools import ToolError  # noqa: E402
from b0.llm import LLM, Backend, DeadlineError, Usage  # noqa: E402

# 按路径加载天枢版的 run.py（bench/run.py 也叫 run），只用它的 prepare()
_spec = importlib.util.spec_from_file_location("swe_run_for_b0", SWE / "run.py")
swe_run = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(swe_run)

EXTRA = ["task", "n_agents", "msg_bytes", "msg_tokens"]


class State(TypedDict, total=False):
    mail: Mail | None  # 正在传的那条消息
    verdict: str  # Reviewer 的结论：通过 / 放弃


class Team:
    """一次任务的四个 Agent 和交接记录。Agent 的历史是各自私有的，不放进图的状态。"""

    def __init__(self, task_id: str, prompt: str, llm: LLM, workdir: Path):
        self.tid = task_id
        self.tag = task_tag(task_id)
        self.prompt = prompt
        self.agents = {
            role: Agent(f"{role}-{task_id}", role, ROLE_PROMPTS[role], llm, workdir, ROLE_TOOLS[role], task=task_id)
            for role in ("planner", "coder", "tester", "reviewer")
        }
        self.base: list[dict] = []  # Coder 第一次收到的 issue 和计划（天枢版的 base_refs）
        self.rejects = 0
        self.msg_bytes = 0
        self.msg_tokens = 0

    def deliver(self, mail: Mail) -> dict:
        self.msg_bytes += mail.nbytes()
        self.msg_tokens += mail.ntokens()
        return {"mail": mail}

    # ---- 四个节点，对应 planner.py、coder.py、tester.py、reviewer.py ----

    def planner(self, state: State) -> dict:
        me = self.agents["planner"]
        issue = me.add("user", self.prompt)
        plan, _ = me.think(ROLE_TOOLS["planner"], MAX_STEPS)
        plan_msg = me.add("user", f"【修复计划】{plan}")
        return self.deliver(Mail("coder", f"请按计划修复这个 issue{self.tag}", [issue, plan_msg]))

    def coder(self, state: State) -> dict:
        me, msg = self.agents["coder"], state["mail"]
        me.receive(msg)
        if not self.base:
            self.base = list(msg.attach)
        summary, _ = me.think(ROLE_TOOLS["coder"], MAX_STEPS)
        diff = me.tool("bash", cmd="git diff")
        return self.deliver(Mail("tester", f"补丁已写好，请跑测试{self.tag}：{summary}", self.base + [diff]))

    def tester(self, state: State) -> dict:
        me, msg = self.agents["tester"], state["mail"]
        me.receive(msg)
        verdict, logs = me.think(ROLE_TOOLS["tester"], MAX_STEPS)
        return self.deliver(Mail("reviewer", f"{verdict}{self.tag}", list(msg.attach) + logs[-1:]))

    def reviewer(self, state: State) -> dict:
        me, msg = self.agents["reviewer"], state["mail"]
        me.receive(msg)
        opinion, _ = me.think(ROLE_TOOLS["reviewer"], MAX_STEPS)
        if opinion.startswith("通过"):
            return {"mail": None, "verdict": "通过"}
        self.rejects += 1
        if self.rejects > MAX_ROUNDS:
            return {"mail": None, "verdict": "放弃"}
        seg = me.add("user", f"【审查意见】{opinion}")
        return self.deliver(Mail("coder", f"补丁打回，请按审查意见修改{self.tag}", [seg]))

    def graph(self):
        g = StateGraph(State)
        for role in ("planner", "coder", "tester", "reviewer"):
            g.add_node(role, getattr(self, role))
        g.add_edge(START, "planner")
        g.add_edge("planner", "coder")
        g.add_edge("coder", "tester")
        g.add_edge("tester", "reviewer")
        g.add_conditional_edges("reviewer", lambda s: END if s.get("verdict") else "coder", ["coder", END])
        return g.compile()


def run(args, usage: Usage | None = None) -> dict:
    task = json.loads((SWE / "tasks" / args.task / "task.json").read_text(encoding="utf-8"))
    timeout = args.timeout or task["timeout_s"]
    backend = Backend.from_config(args.backend)
    if args.base_url:
        backend.base_url = args.base_url
    if getattr(args, "max_inflight", 0):
        backend.max_inflight = args.max_inflight
    workroot = Path(args.workroot)
    workroot.mkdir(parents=True, exist_ok=True)
    tmp = Path(tempfile.mkdtemp(prefix=f"b0-{task['id']}-", dir=workroot))
    work = Path(args.repo) if args.repo else tmp / "repo"
    usage = usage or Usage()
    try:
        if not args.repo:
            swe_run.prepare(task, work)
        t0 = time.monotonic()
        llm = LLM(backend, usage, deadline=t0 + timeout)
        team = Team(task["id"], f"【任务：{task['id']}】\n{task['issue']}", llm, work)
        verdict = "出错"
        try:
            final = team.graph().invoke({}, {"recursion_limit": 4 * (MAX_ROUNDS + 2) + 4})
            verdict = final.get("verdict") or verdict
        except (DeadlineError, RuntimeError, ToolError) as e:
            print(f"B0 {task['id']} 没有跑完：{e}", file=sys.stderr)
        makespan = time.monotonic() - t0
        hidden = tmp / "hidden" / task["hidden_test"]  # 隐藏测试放在库外，Agent 看不到
        hidden.parent.mkdir()
        shutil.copy(SWE / "tasks" / task["id"] / task["hidden_test"], hidden)
        ok = run_hidden_test(work, hidden, task["timeout_s"])
        p95 = usage.p95_ms()
        if args.verbose:
            print(f"B0 {task['id']}：Reviewer 结论 {verdict}，隐藏测试{'通过' if ok else '失败'}", file=sys.stderr)
        return {
            "exp": args.exp,
            "config": args.config,
            "scenario": "swe",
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
            "n_agents": len(team.agents),
            "msg_bytes": team.msg_bytes,
            "msg_tokens": team.msg_tokens,
        }
    finally:
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


def parse(argv=None):
    ap = argparse.ArgumentParser(description="用 LangGraph 跑场景一的一个任务（B0 对照组）")
    ap.add_argument("--task", required=True, help="scenarios/swe/tasks/ 下的任务 ID")
    ap.add_argument("--backend", default="", help="configs/dev.yaml 里的后端名（默认 gateway.default）")
    ap.add_argument("--base-url", default="", help="覆盖后端地址（测试时指向随机端口的模拟服务）")
    ap.add_argument("--max-inflight", type=int, default=0, help="覆盖后端的并发上限（E2 让 B0 和天枢网关一样）")
    ap.add_argument("--exp", default="swe")
    ap.add_argument("--config", default="B0")
    ap.add_argument("--seed", type=int, default=0)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--timeout", type=float, default=0, help="最长跑多少秒（默认 task.json 的 timeout_s）")
    ap.add_argument("--workroot", default=str(Path(tempfile.gettempdir()) / "tianshu-b0"))
    ap.add_argument("--keep", action="store_true", help="保留工作目录")
    ap.add_argument("--repo", default="", help="用已经准备好的库目录（不再复制、打 bug，也不删；实验 E4 的驱动用）")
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
