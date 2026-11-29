"""SDK 通信原语的测试（第 7 章表 7.1）：send、recv、publish、subscribe、黑板 get/cas、wait 的超时参数。
假 tianshud 按 internal/api/bus.go 的行为回复：recv 超时 408，黑板版本不匹配 409 并带当前版本。"""

import json
import os
import socketserver
import tempfile
import threading
import urllib.parse
from http.server import BaseHTTPRequestHandler

import pytest

import tianshu


class FakeBus(BaseHTTPRequestHandler):
    seen = []
    box = []
    board = {}

    def _reply(self, code, obj):
        data = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _handle(self, method):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else None
        url = urllib.parse.urlsplit(self.path)
        q = dict(urllib.parse.parse_qsl(url.query))
        FakeBus.seen.append((method, url.path, q, body))
        key = urllib.parse.unquote(url.path.removeprefix("/v1/board/"))
        if (method, url.path) == ("POST", "/v1/bus/send"):
            FakeBus.box.append(body)
            return self._reply(200, body)
        if (method, url.path) in (("POST", "/v1/bus/publish"), ("POST", "/v1/bus/subscribe")):
            return self._reply(200, body if url.path.endswith("publish") else {"ok": True})
        if (method, url.path) == ("GET", "/v1/bus/recv"):
            if FakeBus.box:
                return self._reply(200, dict(FakeBus.box.pop(0), id="m-1"))
            return self._reply(408, {"error": "等待消息超时或取消"})
        if url.path.startswith("/v1/board/") and method == "GET":
            if key not in FakeBus.board:
                return self._reply(404, {"error": "黑板键不存在"})
            v, ver = FakeBus.board[key]
            return self._reply(200, {"value": v, "version": ver})
        if url.path.startswith("/v1/board/") and method == "PUT":
            cur = FakeBus.board.get(key, (None, 0))[1]
            if body["version"] != cur:
                return self._reply(409, {"error": "版本号不匹配", "version": cur})
            FakeBus.board[key] = (body["value"], cur + 1)
            return self._reply(200, {"version": cur + 1})
        if url.path == "/v1/agents/a-2/wait":
            return self._reply(408, {"error": "timeout"})
        return self._reply(501, {"error": "未实现"})

    def do_GET(self):  # noqa: N802
        self._handle("GET")

    def do_POST(self):  # noqa: N802
        self._handle("POST")

    def do_PUT(self):  # noqa: N802
        self._handle("PUT")

    def address_string(self):
        return "unix"

    def log_message(self, *a):
        pass


class UnixHTTPServer(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


@pytest.fixture
def me():
    path = os.path.join(tempfile.mkdtemp(), "tianshud.sock")
    srv = UnixHTTPServer(path, FakeBus)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    FakeBus.seen, FakeBus.box, FakeBus.board = [], [], {}
    yield tianshu.connect(path, agent_id="a-1").self()
    srv.shutdown()
    srv.server_close()


def test_send_then_recv(me):
    me.send("a-1", "补丁已写好，请跑全部测试", refs=["seg:9f2c41"], deadline_ms=600000)
    sent = FakeBus.seen[0][3]
    assert sent == {
        "id": "",
        "from": "a-1",
        "to": "a-1",
        "topic": "",
        "kind": "request",
        "text": "补丁已写好，请跑全部测试",
        "refs": ["seg:9f2c41"],
        "reply_to": "",
        "deadline_ms": 600000,
    }, "字段照 7.1 节的消息格式"
    m = me.recv(timeout_s=5)
    assert (m.id, m.from_, m.text, m.refs) == ("m-1", "a-1", "补丁已写好，请跑全部测试", ["seg:9f2c41"])
    assert FakeBus.seen[1][2] == {"agent": "a-1", "timeout_s": "5"}


def test_recv_timeout_returns_none(me):
    assert me.recv(timeout_s=1) is None


def test_publish_and_subscribe(me):
    me.subscribe("patch")
    me.publish("patch", "补丁已提交", refs=["seg:1"])
    assert FakeBus.seen[0][3] == {"agent": "a-1", "topic": "patch"}
    assert FakeBus.seen[1][3]["topic"] == "patch" and FakeBus.seen[1][3]["kind"] == "notify"


def test_board_get_and_cas(me):
    b = me.board("swe-team-a-1")
    assert b.get() == (None, 0)
    assert b.cas(0, {"coder": "a-2"}) == 1
    assert b.get() == ({"coder": "a-2"}, 1)
    with pytest.raises(tianshu.BoardConflictError) as e:
        b.cas(0, {"coder": "a-3"})
    assert e.value.version == 1 and e.value.status == 409


def test_wait_timeout_param(me):
    with pytest.raises(tianshu.TianshuError) as e:
        tianshu.Agent(me.client, "a-2").wait(timeout_s=3)
    assert e.value.status == 408
    assert FakeBus.seen[-1][2] == {"timeout_s": "3"}


def test_append_with_kind(me, monkeypatch):
    sent = []
    monkeypatch.setattr(me.client, "request", lambda m, p, b=None: sent.append((p, b)) or {"id": "seg:1"})
    assert me.context().append("user", "issue 原文", kind="task") == "seg:1"
    assert sent[0] == ("/v1/ctx/segments", {"role": "user", "content": "issue 原文", "kind": "task"})
    me.context().append("user", "历史")
    assert "kind" not in sent[2][1], "不给 kind 时不带这个字段，由 tianshud 按 role 定"
