"""SDK 的测试：起一个假的 tianshud（Unix socket 上的 HTTP 服务），
按规划书代码 3.2 的写法走一遍 Coder Agent 的流程，检查每一步发出的请求。"""

import json
import os
import socketserver
import tempfile
import threading
from http.server import BaseHTTPRequestHandler

import pytest

import tianshu

# 假 tianshud 对各接口的回复；没列出的返回 501
ROUTES = {
    ("GET", "/v1/agents/a-1"): {"id": "a-1", "task_id": "t-1", "state": "THINKING"},
    ("GET", "/v1/tasks/t-1"): {"id": "t-1", "prompt": "修复 issue #3", "role": "coder", "deps": []},
    ("POST", "/v1/ctx/segments"): {"id": "seg:9f2c41"},
    ("POST", "/v1/agents/a-1/ctx"): {"version": 2},
    ("POST", "/v1/agents/a-1/llm"): {"text": "", "tool_call": {"name": "bash", "args": {"cmd": "pytest -q"}}},
    ("POST", "/v1/agents/a-1/tool"): {"handle": "seg:77ab03", "exit_code": 0},
    ("POST", "/v1/agents"): {"id": "a-2"},
    ("GET", "/v1/agents/a-2/wait"): {"id": "a-2", "state": "EXITED", "exit_reason": "done"},
    ("GET", "/v1/agents/a-1/ctx"): {"agent": "a-1", "version": 3, "tokens": 40, "segments": []},
    ("GET", "/v1/ctx/segments/seg:77ab03"): {"id": "seg:77ab03", "content": "段 seg:9f 第 1–2 行"},
}


class FakeDaemon(BaseHTTPRequestHandler):
    seen = []

    def _handle(self, method):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else None
        FakeDaemon.seen.append((method, self.path, self.headers.get("X-Agent-Id"), body))
        reply = ROUTES.get((method, self.path))
        code, obj = (200, reply) if reply is not None else (501, {"error": "未实现"})
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):  # noqa: N802
        self._handle("GET")

    def do_POST(self):  # noqa: N802
        self._handle("POST")

    def address_string(self):  # Unix socket 没有客户端地址
        return "unix"

    def log_message(self, *a):
        pass


class UnixHTTPServer(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


@pytest.fixture
def sock():
    d = tempfile.mkdtemp()
    path = os.path.join(d, "tianshud.sock")
    srv = UnixHTTPServer(path, FakeDaemon)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    FakeDaemon.seen = []
    yield path
    srv.shutdown()
    srv.server_close()
    os.unlink(path)


def test_coder_flow_as_in_code_3_2(sock):
    rt = tianshu.connect(sock, agent_id="a-1")
    me = rt.self()
    task = me.task()
    assert (task.id, task.prompt) == ("t-1", "修复 issue #3")

    ctx = me.context()
    ctx.append("user", task.prompt)
    reply = me.llm(ctx, tools=["bash", "read_file", "write_file"])
    assert reply.tool_call is not None and reply.tool_call.name == "bash"

    res = me.tool(reply.tool_call.name, **reply.tool_call.args)
    ctx.append_tool_result(res)

    child = me.spawn(role="tester", inherit_ctx=True, deps=[task.id])
    assert child.wait()["state"] == "EXITED"

    paths = [(m, p) for m, p, _, _ in FakeDaemon.seen]
    assert paths == [
        ("GET", "/v1/agents/a-1"),
        ("GET", "/v1/tasks/t-1"),
        ("POST", "/v1/ctx/segments"),
        ("POST", "/v1/agents/a-1/ctx"),
        ("POST", "/v1/agents/a-1/llm"),
        ("POST", "/v1/agents/a-1/tool"),
        ("POST", "/v1/agents/a-1/ctx"),
        ("POST", "/v1/agents"),
        ("GET", "/v1/agents/a-2/wait"),
    ]
    assert all(agent == "a-1" for _, _, agent, _ in FakeDaemon.seen), "每个请求都要带 X-Agent-Id"
    assert FakeDaemon.seen[5][3] == {"name": "bash", "args": {"cmd": "pytest -q"}}
    assert FakeDaemon.seen[6][3] == {"op": "map", "refs": ["seg:77ab03"]}, "工具结果只传句柄"
    assert FakeDaemon.seen[7][3]["deps"] == ["t-1"] and FakeDaemon.seen[7][3]["parent"] == "a-1"


def test_exit(sock, capsys):
    me = tianshu.connect(sock, agent_id="a-1").self()
    with pytest.raises(SystemExit) as e:
        me.exit(result="完成")
    assert e.value.code == 0
    assert json.loads(capsys.readouterr().out) == {"result": "完成"}


def test_not_implemented_raises(sock):
    me = tianshu.connect(sock, agent_id="a-9").self()
    with pytest.raises(tianshu.DaemonNotImplementedError) as e:
        me.acb()
    assert e.value.status == 501


def test_self_requires_agent_id(sock, monkeypatch):
    monkeypatch.delenv("TIANSHU_AGENT_ID", raising=False)
    with pytest.raises(RuntimeError):
        tianshu.connect(sock).self()


def test_context_read_view_unmap(sock):
    """换入：ctx.read 调内置工具 ctx_read，把结果映射进视图，再读回正文；view、unmap 走视图接口。"""
    ctx = tianshu.connect(sock, agent_id="a-1").self().context()
    assert ctx.read("seg:9f", 1, 2) == "段 seg:9f 第 1–2 行"
    assert ctx.view()["version"] == 3
    ctx.unmap(["seg:77ab03"])
    ctx.set_budget(8000)
    ctx.compress()
    calls = [(m, p, b) for m, p, _, b in FakeDaemon.seen]
    assert calls == [
        ("POST", "/v1/agents/a-1/tool", {"name": "ctx_read", "args": {"id": "seg:9f", "start": 1, "end": 2}}),
        ("POST", "/v1/agents/a-1/ctx", {"op": "map", "refs": ["seg:77ab03"]}),
        ("GET", "/v1/ctx/segments/seg:77ab03", None),
        ("GET", "/v1/agents/a-1/ctx", None),
        ("POST", "/v1/agents/a-1/ctx", {"op": "unmap", "refs": ["seg:77ab03"]}),
        ("POST", "/v1/agents/a-1/ctx", {"op": "budget", "budget": 8000}),
        ("POST", "/v1/agents/a-1/ctx", {"op": "compress"}),
    ]
