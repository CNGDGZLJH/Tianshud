"""模型驱动的工具调用循环验收里 Agent 跑的程序（tool_loop.py 提交它）。

用法：tool_loop_agent.py <sdk|langgraph> <输出目录>

先报到、等 runner 带着 -tool-input 重启 tianshud 后放行（同 ch6_agent.py 的 wait_go）。之后由模型决定调什么工具：
每轮把模型要的工具交给 tianshud 执行，结果作为段映射进视图，再问模型，直到模型给出不调工具的回复。
"""

from __future__ import annotations

import json
import sys
import traceback
from pathlib import Path

HERE = Path(__file__).resolve()
REPO = HERE.parents[2]
for p in ("sdk/python", "adapters/langgraph", "bench/accept"):
    sys.path.insert(0, str(REPO / p))

from ch6_agent import wait_go  # noqa: E402

import tianshu  # noqa: E402

TOOLS = ["list_dir", "read_file", "grep"]
PROMPT = (
    "【工具循环验收】仓库在 repo/ 目录。请依次用工具：先 list_dir 看 repo，再 read_file 读 repo/calc.py，"
    "再 grep 在 repo 里找 def add。三个工具都用过以后，用一句话说明 add 函数做什么，不要再调工具。"
)
MAX_STEPS = 8


def via_sdk(me: tianshu.Agent) -> dict:
    ctx = me.context()
    ctx.append("user", PROMPT)
    calls = []
    for _ in range(MAX_STEPS):
        reply = me.llm(ctx, tools=TOOLS)
        if reply.tool_call is None:
            return {"calls": calls, "final": reply.text}
        name, args = reply.tool_call.name, reply.tool_call.args
        try:
            res = me.tool(name, **args)
            ctx.append_tool_result(res)
            calls.append({"tool": name, "args": args, "ok": True})
        except tianshu.TianshuError as e:
            ctx.append("user", f"工具 {name} 没有成功（{e.status}）：{e.message}")
            calls.append({"tool": name, "args": args, "ok": False, "error": str(e)})
    return {"calls": calls, "final": None}


def via_langgraph(me: tianshu.Agent) -> dict:
    import tianshu_langgraph as tl
    from langchain_core.messages import HumanMessage

    tools = {t.name: t for t in tl.tianshu_tools(TOOLS, agent=me)}
    model = tl.TianshuChatModel(agent=me).bind_tools(list(tools.values()))
    msgs: list = [HumanMessage(PROMPT)]
    calls = []
    for _ in range(MAX_STEPS):
        ai = model.invoke(msgs)
        msgs.append(ai)
        if not ai.tool_calls:
            return {"calls": calls, "final": str(ai.content)}
        for tc in ai.tool_calls:
            tm = tools[tc["name"]].invoke(tc)
            msgs.append(tm)
            calls.append({"tool": tc["name"], "args": tc["args"], "ok": "error" not in (tm.artifact or {})})
    return {"calls": calls, "final": None}


def main() -> int:
    mode, out = sys.argv[1], Path(sys.argv[2])
    me = tianshu.connect().self()
    try:
        wait_go(me, out)
        r = via_sdk(me) if mode == "sdk" else via_langgraph(me)
        result = {"agent": me.id, **r, "view": me.context().view()}
    except Exception:  # noqa: BLE001
        result = {"agent": me.id, "error": traceback.format_exc()}
    (out / f"{mode}.json").write_text(json.dumps(result, ensure_ascii=False, indent=1), encoding="utf-8")
    me.exit(result="tool-loop")
    return 0


if __name__ == "__main__":
    sys.exit(main())
