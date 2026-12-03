"""AutoGen 适配器的测试：模型客户端只把新消息带给 tianshud、工具和代码执行器走天枢工具，
以及原样的 AssistantAgent、CodeExecutorAgent 在假 tianshud 上跑通。"""

import asyncio
import json
import sys
import tempfile
import threading
from pathlib import Path

import pytest

pytest.importorskip("autogen_agentchat")

from autogen_core import CancellationToken  # noqa: E402
from autogen_core.code_executor import CodeBlock  # noqa: E402
from autogen_core.models import (  # noqa: E402
    AssistantMessage,
    FunctionExecutionResult,
    FunctionExecutionResultMessage,
    SystemMessage,
    UserMessage,
)
from autogen_core.tools import FunctionTool  # noqa: E402

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path[:0] = [str(ROOT / "adapters" / "autogen"), str(ROOT / "tools"), str(ROOT / "scenarios" / "swe" / "tests")]

import fake_tianshud  # noqa: E402
import mock_llm  # noqa: E402
import tianshu_autogen as ta  # noqa: E402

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
    def __init__(self, replies, aid="a-1", fail=None):
        self.id, self.replies, self.calls, self.mapped, self.segs, self.fail = aid, list(replies), [], [], {}, fail
        self.tool_calls = []
        self.client = StubClient(self)

    def context(self):
        return StubCtx(self)

    def llm(self, ctx, tools=None, messages=None):
        self.calls.append({"tools": tools, "messages": messages})
        return self.replies.pop(0)

    def tool(self, name, **args):
        self.tool_calls.append((name, args))
        if self.fail:
            raise tianshu.TianshuError(self.fail, "失败了")
        h = f"seg:{len(self.segs)}"
        self.segs[h] = f"{name} 的输出 {len(self.segs)}\n"
        return {"handle": h, "exit_code": self.exit_codes.pop(0) if getattr(self, "exit_codes", None) else 0}


def reply(text="", call=None):
    return tianshu.Reply(text=text, tool_call=tianshu.ToolCall(*call) if call else None, usage={"prompt_tokens": 5})


def test_only_new_messages_go_to_view():
    me = StubAgent([reply("好的"), reply("第二次")])
    client = ta.TianshuChatCompletionClient(me)
    msgs = [SystemMessage(content="你是 Coder"), UserMessage(content="修 bug", source="user")]
    r = asyncio.run(client.create(msgs))
    assert r.content == "好的" and r.finish_reason == "stop" and r.usage.prompt_tokens == 5
    assert me.calls[0]["messages"] == [
        {"role": "system", "content": "你是 Coder"},
        {"role": "user", "content": "修 bug"},
    ]
    more = msgs + [AssistantMessage(content="好的", source="coder"), UserMessage(content="再看看", source="reviewer")]
    asyncio.run(client.create(more))
    assert me.calls[1]["messages"] == [{"role": "user", "content": "[reviewer] 再看看"}]
    assert client.total_usage().prompt_tokens == 10


def test_tool_call_and_result_not_duplicated():
    me = StubAgent([reply(call=("list_dir", {"path": "."})), reply("看完了")])
    tools = ta.tianshu_tools(["list_dir"], agent=me)
    client = ta.TianshuChatCompletionClient(me)
    msgs = [UserMessage(content="看看仓库", source="user")]
    r = asyncio.run(client.create(msgs, tools=tools))
    assert r.finish_reason == "function_calls" and r.content[0].name == "list_dir"
    assert json.loads(r.content[0].arguments) == {"path": "."} and me.calls[0]["tools"] == ["list_dir"]
    out = asyncio.run(tools[0].run_json({"path": "."}, CancellationToken()))
    assert me.mapped == ["seg:0"]
    msgs += [
        AssistantMessage(content=r.content, source="coder"),
        FunctionExecutionResultMessage(
            content=[FunctionExecutionResult(content=out, call_id=r.content[0].id, name="list_dir", is_error=False)]
        ),
    ]
    asyncio.run(client.create(msgs, tools=tools))
    assert me.calls[1]["messages"] == [], "工具结果段执行时已经进了视图"


def test_local_tools_need_opt_in():
    async def rm_rf(path: str) -> str:
        """删除目录。"""
        return path

    local = FunctionTool(rm_rf, description="删除目录")
    msgs = [UserMessage(content="x", source="user")]
    with pytest.raises(ValueError, match="绕过能力表和沙箱"):
        asyncio.run(ta.TianshuChatCompletionClient(StubAgent([])).create(msgs, tools=[local]))
    me = StubAgent([reply("ok")])
    asyncio.run(ta.TianshuChatCompletionClient(me, allow_local_tools=True).create(msgs, tools=[local]))


def test_code_executor_uses_bash_tool():
    me = StubAgent([])
    ex = ta.TianshuCodeExecutor(me)
    blocks = [CodeBlock(code="print(1 + 1)", language="python"), CodeBlock(code="ls", language="sh")]
    r = asyncio.run(ex.execute_code_blocks(blocks, CancellationToken()))
    assert r.exit_code == 0 and r.output == "bash 的输出 0\nbash 的输出 1\n"
    assert (
        me.tool_calls[0][1]["cmd"].startswith("python3 - <<'TIANSHU_EOF_")
        and "print(1 + 1)" in me.tool_calls[0][1]["cmd"]
    )
    assert me.tool_calls[1] == ("bash", {"cmd": "ls"})
    r = asyncio.run(ex.execute_code_blocks([CodeBlock(code="x", language="rust")], CancellationToken()))
    assert r.exit_code == 1 and "rust" in r.output
    slow = ta.TianshuCodeExecutor(StubAgent([], fail=504))
    r = asyncio.run(slow.execute_code_blocks([CodeBlock(code="sleep 999", language="bash")], CancellationToken()))
    assert r.exit_code == 124 and "504" in r.output
    # 命令跑完但退出码非零（tianshud 回 200 带 exit_code）：输出照给，后面的代码块不再执行
    failing = StubAgent([])
    failing.exit_codes = [2]
    blocks = [CodeBlock(code="exit 2", language="sh"), CodeBlock(code="ls", language="sh")]
    r = asyncio.run(ta.TianshuCodeExecutor(failing).execute_code_blocks(blocks, CancellationToken()))
    assert r.exit_code == 2 and r.output == "bash 的输出 0\n" and len(failing.tool_calls) == 1


def test_executor_output_not_repeated_in_next_message():
    me = StubAgent([reply("好")])
    asyncio.run(ta.TianshuCodeExecutor(me).execute_code_blocks([CodeBlock("ls", "sh")], CancellationToken()))
    msgs = [UserMessage(content="执行结果：\nbash 的输出 0\n结束", source="runner")]
    asyncio.run(ta.TianshuChatCompletionClient(me).create(msgs))
    assert me.calls[0]["messages"][0]["content"] == f"[runner] 执行结果：\n{ta.STUB}结束"


# ---- 端到端：原样的 AutoGen Agent，换上天枢的模型客户端、工具和代码执行器 ----


@pytest.fixture
def daemon():
    script = [json.dumps({"tool": "list_dir", "args": {"path": "."}}), "仓库里有 a.txt"]
    llm = mock_llm.make_server(port=0, delay=False, script=script)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    d = Path(tempfile.mkdtemp(prefix="ag-adapter-"))
    (d / "logs").mkdir()
    (d / "repo").mkdir()
    (d / "repo" / "a.txt").write_text("hello\n")
    sock = str(d / "ts.sock")
    srv, st = fake_tianshud.make_server(sock, f"http://127.0.0.1:{llm.server_address[1]}/v1", d / "logs")
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    # 测试进程自己充当一个 Agent：先登记一个占位进程拿到 ID（假 tianshud 按 X-Agent-Id 认人）
    t = tianshu.Client(sock).request(
        "POST", "/v1/tasks", {"role": "coder", "program": ["sleep", "60"], "workdir": str(d / "repo")}
    )
    me = tianshu.Agent(tianshu.Client(sock, agent_id=t["agent_id"]), t["agent_id"])
    yield me, st
    st.kill_all()
    for s in (srv, llm):
        s.shutdown()
        s.server_close()


def test_assistant_agent_on_tianshu(daemon):
    from autogen_agentchat.agents import AssistantAgent

    me, st = daemon
    agent = AssistantAgent(
        "coder",
        model_client=ta.TianshuChatCompletionClient(me),
        tools=ta.tianshu_tools(["list_dir"], agent=me),
        reflect_on_tool_use=True,
    )
    result = asyncio.run(agent.run(task="看看仓库里有什么"))
    assert result.messages[-1].content == "仓库里有 a.txt"
    a = st.agents[me.id]
    assert a["usage"]["llm_calls"] == 2 and a["usage"]["tool_calls"] == 1
    view = [st.segments[s] for s in st.views[me.id]]
    assert [s["role"] for s in view] == ["system", "user", "assistant", "tool", "assistant"]
    assert sum("a.txt" in s["content"] for s in view if s["role"] != "assistant") == 1, "工具输出只进视图一次"


@pytest.mark.filterwarnings("ignore:No approval function set")
def test_code_executor_agent_on_tianshu(daemon):
    from autogen_agentchat.agents import CodeExecutorAgent

    me, st = daemon
    runner = CodeExecutorAgent("runner", code_executor=ta.TianshuCodeExecutor(me))
    result = asyncio.run(runner.run(task="```python\nprint(6 * 7)\n```"))
    assert "42" in result.messages[-1].content
    assert st.agents[me.id]["usage"]["tool_calls"] == 1
