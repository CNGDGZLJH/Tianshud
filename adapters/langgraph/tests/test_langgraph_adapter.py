"""LangGraph 适配器的测试：消息只把新的带给 tianshud、工具结果按句柄进视图、节点包成子 Agent 端到端跑通。"""

import json
import sys
import tempfile
import threading
import time
from pathlib import Path

import pytest

pytest.importorskip("langgraph")

from langchain_core.messages import AIMessage, HumanMessage, SystemMessage, ToolMessage  # noqa: E402
from langchain_core.tools import tool  # noqa: E402

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path[:0] = [str(ROOT / "adapters" / "langgraph"), str(ROOT / "tools"), str(ROOT / "scenarios" / "swe" / "tests")]

import fake_tianshud  # noqa: E402
import mock_llm  # noqa: E402
import tianshu_langgraph as tl  # noqa: E402

import tianshu  # noqa: E402


class StubCtx:
    def __init__(self, agent):
        self.agent = agent

    def map(self, refs):
        self.agent.mapped.extend(refs)


class StubClient:
    def __init__(self, agent):
        self.agent = agent

    def request(self, method, path, body=None):
        assert method == "GET" and path.startswith("/v1/ctx/segments/")
        return {"content": self.agent.segs[path.rsplit("/", 1)[1]]}


class StubAgent:
    """记下每次 /llm 带了什么，按顺序给回复。"""

    def __init__(self, replies, aid="a-1"):
        self.id, self.replies, self.calls, self.mapped, self.segs = aid, list(replies), [], [], {}
        self.client = StubClient(self)

    def context(self):
        return StubCtx(self)

    def llm(self, ctx, tools=None, messages=None):
        self.calls.append({"tools": tools, "messages": messages})
        return self.replies.pop(0)

    def tool(self, name, **args):
        h = f"seg:{len(self.segs)}"
        self.segs[h] = f"{name} {json.dumps(args)} 的输出"
        return {"handle": h}


def reply(text="", call=None):
    return tianshu.Reply(text=text, tool_call=tianshu.ToolCall(*call) if call else None, usage={"prompt_tokens": 7})


def test_only_new_messages_go_to_view():
    me = StubAgent([reply("好的"), reply("第二次")])
    model = tl.TianshuChatModel(agent=me)
    msgs = [SystemMessage("你是 Coder"), HumanMessage("修 bug")]
    ai = model.invoke(msgs)
    assert ai.content == "好的" and ai.usage_metadata["input_tokens"] == 7
    assert me.calls[0]["messages"] == [
        {"role": "system", "content": "你是 Coder"},
        {"role": "user", "content": "修 bug"},
    ]
    model.invoke(msgs + [ai, HumanMessage("再看看")])
    assert me.calls[1]["messages"] == [{"role": "user", "content": "再看看"}], "我自己的回复已经在视图里，不能再带"


def test_tool_results_enter_view_by_handle():
    me = StubAgent([reply(call=("list_dir", {"path": "."})), reply("看完了")])
    tools = tl.tianshu_tools(["list_dir"], agent=me)
    model = tl.TianshuChatModel(agent=me).bind_tools(tools)
    msgs = [HumanMessage("看看仓库")]
    ai = model.invoke(msgs)
    assert ai.tool_calls[0]["name"] == "list_dir" and ai.tool_calls[0]["args"] == {"path": "."}
    tm = tools[0].invoke(ai.tool_calls[0])
    assert isinstance(tm, ToolMessage) and tm.artifact == {"handle": "seg:0", "agent": "a-1"}
    assert me.mapped == ["seg:0"] and "list_dir" in tm.content
    model.invoke(msgs + [ai, tm])
    assert me.calls[1] == {"tools": ["list_dir"], "messages": []}, "工具结果段执行时已经进了视图"


def test_messages_from_other_agents():
    me = StubAgent([reply("收到")])
    other_ai = AIMessage("我改好了", tool_calls=[{"name": "bash", "args": {"cmd": "ls"}, "id": "c1"}])
    other_ai.additional_kwargs[tl.MARK] = "a-9"
    other_tool = ToolMessage("别人的输出", tool_call_id="c1", artifact={"handle": "seg:x", "agent": "a-9"})
    tl.TianshuChatModel(agent=me).invoke([other_ai, other_tool])
    sent = me.calls[0]["messages"]
    assert sent[0]["role"] == "assistant" and "调用工具 bash" in sent[0]["content"]
    assert len(sent) == 1 and me.mapped == ["seg:x"], "别人的工具结果按句柄映射，正文不复制"


def test_local_tools_need_opt_in():
    @tool
    def rm_rf(path: str) -> str:
        """删除目录。"""
        return path

    with pytest.raises(ValueError, match="绕过能力表和沙箱"):
        tl.TianshuChatModel(agent=StubAgent([])).bind_tools([rm_rf])
    tl.TianshuChatModel(agent=StubAgent([]), allow_local_tools=True).bind_tools([rm_rf])


def test_node_must_be_module_level():
    with pytest.raises(ValueError, match="模块顶层"):
        tl.agent_node(lambda s: s)


# ---- 端到端：假 tianshud + 模拟服务，图的驱动者和两个节点各是一个 Agent ----

SCRIPT = ["计划：先列目录", json.dumps({"tool": "list_dir", "args": {"path": "."}}), "仓库里有 a.txt"]


@pytest.fixture
def daemon():
    llm = mock_llm.make_server(port=0, delay=False, script=SCRIPT)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    d = Path(tempfile.mkdtemp(prefix="lg-adapter-"))
    (d / "logs").mkdir()
    (d / "repo").mkdir()
    (d / "repo" / "a.txt").write_text("hello\n")
    sock = str(d / "ts.sock")
    srv, st = fake_tianshud.make_server(sock, f"http://127.0.0.1:{llm.server_address[1]}/v1", d / "logs")
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield sock, st, d
    st.kill_all()
    for s in (srv, llm):
        s.shutdown()
        s.server_close()


def run_graph(sock, d, mode):
    client = tianshu.Client(sock)
    argv = [sys.executable, str(HERE / "lg_graph.py"), mode]
    t = client.request("POST", "/v1/tasks", {"role": "graph", "program": argv, "workdir": str(d / "repo")})
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        try:
            return t["agent_id"], client.request("GET", f"/v1/agents/{t['agent_id']}/wait?timeout_s=30")
        except tianshu.TianshuError as e:
            if e.status != 408:
                raise
    raise AssertionError("图没有跑完")


def test_each_node_is_an_agent(daemon):
    sock, st, d = daemon
    aid, status = run_graph(sock, d, "ok")
    log = (d / "logs" / f"{aid}-graph.log").read_text()
    assert status["state"] == "EXITED", log
    out = json.loads(log.strip().splitlines()[-1])
    assert [m[1] for m in out["messages"]][-1] == "仓库里有 a.txt"
    roles = {a["role"]: a for a in st.agents.values()}
    assert set(roles) == {"graph", "planner", "worker"}
    assert roles["planner"]["parent"] == aid and roles["worker"]["parent"] == aid
    assert roles["planner"]["usage"]["llm_calls"] == 1 and roles["worker"]["usage"]["llm_calls"] == 2
    assert roles["graph"]["usage"]["llm_calls"] == 0, "驱动者自己不调模型"
    worker_view = [st.segments[s] for s in st.views[roles["worker"]["id"]]]
    tool_segs = [s for s in worker_view if s["role"] == "tool"]
    assert len(tool_segs) == 1 and "a.txt" in tool_segs[0]["content"], "工具结果段只进视图一次"
    assert not any("a.txt" in s["content"] and s["role"] == "user" for s in worker_view)


def test_node_error_reaches_graph(daemon):
    sock, st, d = daemon
    aid, status = run_graph(sock, d, "fail")
    log = (d / "logs" / f"{aid}-graph.log").read_text()
    assert status["state"] == "FAILED" and status["exit_code"] == 3, log
    err = json.loads(log.strip().splitlines()[-1])["error"]
    assert "故意失败" in err
