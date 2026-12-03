"""测试用的图：plan、work 两个节点各包成一个天枢 Agent。由假 tianshud 当作任务程序启动（图的驱动者也是一个 Agent）。

argv[1] 是 ok 或 fail：fail 时 work 节点抛异常，检查错误能传回图里。
"""

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(ROOT / "sdk" / "python"), str(ROOT / "adapters" / "langgraph")]

import tianshu_langgraph as tl  # noqa: E402
from langchain_core.messages import HumanMessage  # noqa: E402
from langgraph.graph import END, START, MessagesState, StateGraph  # noqa: E402

model = tl.TianshuChatModel()
tools = {t.name: t for t in tl.tianshu_tools(["list_dir"])}


@tl.agent_node(role="planner")
def plan(state: MessagesState) -> dict:
    return {"messages": [model.invoke(state["messages"])]}


@tl.agent_node(role="worker")
def work(state: MessagesState) -> dict:
    if "失败" in state["messages"][0].content:
        raise ValueError("故意失败")
    bound = model.bind_tools(list(tools.values()))
    msgs = list(state["messages"])
    while True:  # 模型和工具来回，整个循环都在这个 Agent 里
        ai = bound.invoke(msgs)
        msgs.append(ai)
        if not ai.tool_calls:
            break
        msgs += [tools[tc["name"]].invoke(tc) for tc in ai.tool_calls]
    return {"messages": msgs[len(state["messages"]) :]}


def build():
    g = StateGraph(MessagesState)
    g.add_node("plan", plan)
    g.add_node("work", work)
    g.add_edge(START, "plan")
    g.add_edge("plan", "work")
    g.add_edge("work", END)
    return g.compile()


if __name__ == "__main__":
    prompt = "看看仓库里有什么" if sys.argv[1:] != ["fail"] else "这次要失败"
    try:
        out = build().invoke({"messages": [HumanMessage(prompt)]})
    except tl.AgentNodeError as e:
        print(json.dumps({"error": str(e)}, ensure_ascii=False), flush=True)
        sys.exit(3)
    print(json.dumps({"messages": [[m.type, m.content] for m in out["messages"]]}, ensure_ascii=False), flush=True)
