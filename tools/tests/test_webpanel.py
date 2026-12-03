"""观测面板后端的测试：关键路径、时间线分段、演示数据、连假 tianshud 的实时模式、HTTP 与 SSE。"""

import json
import socket
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import webpanel  # noqa: E402


def test_critical_path_follows_longest_est():
    tasks = [
        {"id": "a", "est": 1},
        {"id": "b", "deps": ["a"], "est": 5},
        {"id": "c", "deps": ["a"], "est": 1},
        {"id": "d", "deps": ["b", "c"], "est": 1},
        {"id": "e", "deps": ["zzz"]},  # 依赖不在列表里
    ]
    assert webpanel.critical_path(tasks) == ["a", "b", "d"]
    assert webpanel.critical_path([]) == []
    # 成环不死循环
    assert webpanel.critical_path([{"id": "x", "deps": ["y"]}, {"id": "y", "deps": ["x"]}])


def test_task_levels_count_parent_as_dependency():
    tasks = [{"id": "p"}, {"id": "c1", "parent": "p"}, {"id": "c2", "deps": ["c1"], "parent": "p"}]
    assert webpanel.task_levels(tasks) == {"p": 0, "c1": 1, "c2": 2}


def test_spans_from_transitions_accept_go_field_names():
    # store.Transition 没有 json 标签，tianshud 返回的是 Go 字段名
    rows = [
        {"Seq": 2, "To": "THINKING", "At": "2026-12-03T01:00:02.123456789Z", "Reason": "llm"},
        {"Seq": 1, "To": "READY", "At": "2026-12-03T01:00:00Z"},
        {"Seq": 3, "To": "WAITING", "At": "2026-12-03T01:00:05Z"},
    ]
    sp = webpanel.spans(rows)
    assert [s["state"] for s in sp] == ["READY", "THINKING", "WAITING"]
    assert sp[0]["end"] == pytest.approx(sp[1]["start"])
    assert sp[1]["end"] - sp[1]["start"] == pytest.approx(2.876544, abs=1e-5)
    assert sp[-1]["end"] is None  # 还没结束的一段由页面画到当前时间
    exited = webpanel.spans([*rows, {"Seq": 4, "To": "EXITED", "At": "2026-12-03T01:00:09Z"}])
    assert exited[-1]["end"] == exited[-1]["start"]


def test_parse_time_handles_zero_and_nanoseconds():
    assert webpanel.parse_time("0001-01-01T00:00:00Z") is None
    assert webpanel.parse_time(None) is None
    a = webpanel.parse_time("2026-12-03T09:00:00.5+08:00")
    b = webpanel.parse_time("2026-12-03T01:00:00.500000001Z")
    assert a == pytest.approx(b)


def test_demo_plays_scenario_one_with_five_agents():
    hub = webpanel.Hub()
    demo = webpanel.DemoSource(hub)
    demo.t0 = time.time() - (demo.end - 1)  # 当成剧本刚播完、还没从头再来
    demo.step()
    snap = hub.snapshot
    assert snap["mode"] == "demo"
    assert [a["id"] for a in snap["agents"]] == ["a-1", "a-2", "a-3", "a-4", "a-5"]
    states = {s["state"] for row in snap["timeline"] for s in row["spans"]}
    assert {"READY", "THINKING", "ACTING", "WAITING", "EXITED"} <= states
    assert snap["dag"]["critical"] == ["T1", "T2", "T3", "T4", "T5", "T6"]
    assert any(e["data"]["tool"] == "bash" for e in snap["security"]["denials"])
    (ap,) = snap["security"]["approvals"]
    assert demo.approve("nope", "approve")[0] == 404
    assert demo.approve(ap["data"]["id"], "reject")[0] == 200
    assert hub.snapshot["security"]["approvals"] == []
    usage = {a["id"]: a["usage"] for a in snap["agents"]}
    assert all(u["llm_calls"] > 0 for u in usage.values())


def test_hub_only_bumps_version_on_real_change():
    hub = webpanel.Hub()
    hub.set_snapshot({"now": 1, "agents": []})
    hub.set_snapshot({"now": 2, "agents": []})
    assert hub.version == 1
    hub.set_snapshot({"now": 3, "agents": [{"id": "a-1"}]})
    assert hub.version == 2


# ---------------------------------------------------------------- 假 tianshud（Unix socket）


class FakeTianshud:
    """回答 /v1/agents、/v1/tasks、transitions，/v1/events 推两条事件后挂着。"""

    def __init__(self, path: str):
        fake = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def address_string(self):
                return "unix"

            def do_GET(self):  # noqa: N802
                if self.path == "/v1/events":
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.end_headers()
                    for i, ev in enumerate(fake.events, 1):
                        self.wfile.write(f"id: {i}\ndata: {json.dumps(ev)}\n\n".encode())
                        self.wfile.flush()
                    fake.done.wait(5)
                    return
                body = {
                    "/v1/agents": [
                        {"id": "a-1", "role": "planner", "state": "WAITING", "updated": "u1", "usage": {}},
                        {"id": "a-2", "role": "coder", "state": "THINKING", "updated": "u2", "usage": {}},
                    ],
                    "/v1/tasks": [{"id": "t-1", "role": "planner", "state": "RUNNING", "agent_id": "a-1"}],
                    "/v1/agents/a-1/transitions": [{"Seq": 1, "To": "READY", "At": "2026-12-03T01:00:00Z"}],
                    "/v1/agents/a-2/transitions": [{"Seq": 2, "To": "THINKING", "At": "2026-12-03T01:00:01Z"}],
                }.get(self.path)
                fake.hits.append(self.path)
                data = json.dumps(body).encode()
                self.send_response(200 if body is not None else 404)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        class UnixServer(ThreadingHTTPServer):
            address_family = socket.AF_UNIX

            def server_bind(self):
                self.socket.bind(self.server_address)
                self.server_name, self.server_port = "localhost", 0

        self.events = [
            {"seq": 1, "kind": "policy.deny", "agent": "a-2", "time": "2026-12-03T01:00:02Z", "data": {"tool": "bash"}},
            {"seq": 2, "kind": "llm.call", "agent": "a-2", "time": "2026-12-03T01:00:03Z", "data": {}},
        ]
        self.hits: list[str] = []
        self.done = threading.Event()
        self.srv = UnixServer(path, H)
        self.srv.daemon_threads = True
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.done.set()
        self.srv.shutdown()
        self.srv.server_close()


@pytest.fixture
def fake_sock():
    with tempfile.TemporaryDirectory() as d:
        path = str(Path(d) / "t.sock")
        fake = FakeTianshud(path)
        yield path, fake
        fake.close()


def wait_for(cond, timeout=5.0):
    end = time.time() + timeout
    while time.time() < end:
        if cond():
            return True
        time.sleep(0.02)
    return False


def test_live_source_reads_tianshud(fake_sock):
    path, fake = fake_sock
    hub = webpanel.Hub()
    live = webpanel.LiveSource(path, hub, interval=0.05)
    live.start()
    try:
        assert wait_for(lambda: hub.event_seq == 2)
        assert wait_for(lambda: hub.snapshot.get("security", {}).get("denials"))
        snap = hub.snapshot
        assert snap["mode"] == "live"
        assert [a["id"] for a in snap["agents"]] == ["a-1", "a-2"]
        assert snap["dag"]["nodes"][0]["agent"] == "a-1"
        assert [r["spans"][0]["state"] for r in snap["timeline"]] == ["READY", "THINKING"]
        assert any("审批接口" in m for m in snap["missing"])
        # updated 没变就不重复拉 transitions
        n = fake.hits.count("/v1/agents/a-1/transitions")
        time.sleep(0.2)
        assert fake.hits.count("/v1/agents/a-1/transitions") == n
        assert live.approve("x", "approve")[0] == 501
    finally:
        live.stop.set()


def test_live_source_reports_unreachable_daemon():
    hub = webpanel.Hub()
    live = webpanel.LiveSource("/nonexistent/tianshud.sock", hub)
    live.poll_once()
    assert hub.snapshot["agents"] == []
    assert "连不上 tianshud" in hub.snapshot["missing"][0]


# ---------------------------------------------------------------- 面板自己的 HTTP 与 SSE


@pytest.fixture
def panel():
    hub = webpanel.Hub()
    demo = webpanel.DemoSource(hub, speed=50.0, interval=0.05)
    demo.start()
    srv = webpanel.serve("127.0.0.1", 0, demo, hub)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{srv.server_address[1]}", hub
    demo.stop.set()
    srv.shutdown()
    srv.server_close()


def test_static_files_and_snapshot(panel):
    base, hub = panel
    for path, needle in [("/", "天枢观测面板"), ("/app.js", "EventSource"), ("/style.css", "--thinking")]:
        with urllib.request.urlopen(base + path, timeout=5) as r:
            assert needle in r.read().decode()
    with pytest.raises(urllib.error.HTTPError) as e:
        urllib.request.urlopen(base + "/../webpanel.py", timeout=5)
    assert e.value.code == 404
    assert wait_for(lambda: hub.version > 0)
    with urllib.request.urlopen(base + "/api/snapshot", timeout=5) as r:
        ids = [a["id"] for a in json.load(r)["agents"]]  # 循环播放，只列已经派生的
    assert set(ids) <= {"a-1", "a-2", "a-3", "a-4", "a-5"}


def test_sse_pushes_snapshot_then_updates(panel):
    base, hub = panel
    assert wait_for(lambda: hub.version > 0)
    with urllib.request.urlopen(base + "/api/events", timeout=5) as r:
        assert r.headers["Content-Type"] == "text/event-stream"
        kinds = []
        for raw in r:
            line = raw.decode().rstrip("\n")
            if line.startswith("event: "):
                kinds.append(line[7:])
            if kinds.count("snapshot") >= 2 and "event" in kinds:
                break
        assert kinds[0] == "snapshot"


def test_approval_endpoint_validates(panel):
    base, _ = panel

    def post(path, body):
        req = urllib.request.Request(base + path, data=json.dumps(body).encode(), method="POST")
        try:
            with urllib.request.urlopen(req, timeout=5) as r:
                return r.status
        except urllib.error.HTTPError as e:
            return e.code

    assert post("/api/approvals/ap-1", {"decision": "maybe"}) == 400
    assert post("/api/approvals/none", {"decision": "approve"}) == 404
    assert post("/api/other", {}) == 404
