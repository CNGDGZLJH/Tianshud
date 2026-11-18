"""SDK 的测试：起一个假的 tianshud（Unix socket 上的 HTTP 服务），检查请求和错误处理。"""

import json
import os
import socketserver
import tempfile
import threading
from http.server import BaseHTTPRequestHandler

import pytest

import tianshu


class FakeDaemon(BaseHTTPRequestHandler):
    seen = []

    def _reply(self, code, obj):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):  # noqa: N802
        FakeDaemon.seen.append(("GET", self.path, self.headers.get("X-Agent-Id")))
        if self.path == "/v1/health":
            self._reply(200, {"ok": True, "version": "test"})
        else:
            self._reply(501, {"error": "未实现", "path": "GET " + self.path})

    def do_POST(self):  # noqa: N802
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else None
        FakeDaemon.seen.append(("POST", self.path, body))
        self._reply(501, {"error": "未实现"})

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


def test_health(sock):
    assert tianshu.connect(sock).health()["ok"] is True


def test_not_implemented_raises(sock):
    me = tianshu.connect(sock, agent_id="a-1").self()
    with pytest.raises(tianshu.DaemonNotImplementedError) as e:
        me.tool("bash", cmd="pytest -q")
    assert e.value.status == 501
    method, path, body = FakeDaemon.seen[-1]
    assert (method, path) == ("POST", "/v1/agents/a-1/tool")
    assert body == {"name": "bash", "args": {"cmd": "pytest -q"}}


def test_agent_id_header(sock):
    me = tianshu.connect(sock, agent_id="a-7").self()
    with pytest.raises(tianshu.DaemonNotImplementedError):
        me.acb()
    assert FakeDaemon.seen[-1] == ("GET", "/v1/agents/a-7", "a-7")


def test_self_requires_agent_id(sock, monkeypatch):
    monkeypatch.delenv("TIANSHU_AGENT_ID", raising=False)
    with pytest.raises(RuntimeError):
        tianshu.connect(sock).self()
