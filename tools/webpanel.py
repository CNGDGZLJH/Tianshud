#!/usr/bin/env python3
"""天枢观测面板的后端（规划书 8.7 节）：把 web/ 下的页面和 tianshud 的数据一起交给浏览器。

浏览器连不上 Unix socket，所以由这个小服务转一手：

- ``GET /``、``/app.js``、``/style.css``：web/ 下的静态文件；
- ``GET /api/snapshot``：一份完整快照（Agent 列表、任务 DAG 与关键路径、时间线、安全面板）；
- ``GET /api/events``：SSE。连上先推一份快照和最近的事件，之后快照有变化推 ``snapshot``，
  tianshud 来一条事件推一条 ``event``；
- ``POST /api/approvals/<id>``：审批（8.4 节，P2）。tianshud 还没有审批接口，实时模式返回 501。

两种数据来源：

- 实时（默认）：经 Unix socket 读 tianshud。``/v1/agents``、``/v1/tasks``、
  ``/v1/agents/{id}/transitions`` 每秒轮询一次；``/v1/events`` 以运维身份订阅全部事件，
  所以要用 root 运行（tianshud 只接受 root 和 Agent 进程）：
  ``sudo python3 tools/webpanel.py --socket /run/tianshu/tianshud.sock``；
- 演示（``--demo``）：不连 tianshud，按场景一的流程生成 5 个 Agent 的假数据，循环播放。
  页面右上角会标「演示数据」。

只用标准库；默认只监听 127.0.0.1。
"""

from __future__ import annotations

import argparse
import http.client
import itertools
import json
import random
import socket
import threading
import time
from collections import deque
from datetime import UTC, datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

WEB_DIR = Path(__file__).resolve().parent.parent / "web"
STATIC = {
    "/": ("index.html", "text/html; charset=utf-8"),
    "/index.html": ("index.html", "text/html; charset=utf-8"),
    "/app.js": ("app.js", "text/javascript; charset=utf-8"),
    "/style.css": ("style.css", "text/css; charset=utf-8"),
}
EVENT_RING = 500  # 内存里留最近多少条事件（安全面板、时间线标记用）
SECURITY_KINDS = ("policy.deny", "approval.request", "approval.decided")

# tianshud 还没有、面板只能空着或用假数据的东西，页面上原样列出来。
MISSING_LIVE = [
    "状态转换没有实时事件：时间线靠每秒轮询 /v1/agents/{id}/transitions，最多晚 1 秒",
    "没有审批接口（8.4 节，P2）：待审批列表为空，同意、拒绝按钮不可用",
    "没有 eBPF 内核事件（8.7 节，王浩第 3 周）：时间线上只有模型调用和工具调用",
]


def now_iso() -> str:
    return datetime.now(UTC).isoformat().replace("+00:00", "Z")


def parse_time(s: str | None) -> float | None:
    """把 RFC 3339 时间（Go 的 time.Time，可能带纳秒）转成 Unix 秒。"""
    if not s or s.startswith("0001-"):
        return None
    s = s.replace("Z", "+00:00")
    if "." in s:  # Python 只认到微秒
        head, rest = s.split(".", 1)
        digits = "".join(itertools.takewhile(str.isdigit, rest))
        s = f"{head}.{digits[:6].ljust(6, '0')}{rest[len(digits) :]}"
    try:
        return datetime.fromisoformat(s).timestamp()
    except ValueError:
        return None


# ---------------------------------------------------------------- 快照里的计算


def critical_path(tasks: list[dict]) -> list[str]:
    """任务 DAG 的关键路径：沿 deps 的边，节点权重取 est（缺省 1），返回最长那条路上的任务 ID。"""
    by_id = {t["id"]: t for t in tasks}
    memo: dict[str, tuple[float, list[str]]] = {}

    def longest(tid: str, seen: frozenset[str]) -> tuple[float, list[str]]:
        if tid in memo:
            return memo[tid]
        t = by_id[tid]
        best: tuple[float, list[str]] = (0.0, [])
        for d in t.get("deps") or []:
            if d in by_id and d not in seen:  # 依赖不在列表里或成环时跳过
                cand = longest(d, seen | {tid})
                if cand[0] > best[0]:
                    best = cand
        res = (best[0] + float(t.get("est") or 1.0), [*best[1], tid])
        memo[tid] = res
        return res

    path: tuple[float, list[str]] = (0.0, [])
    for tid in by_id:
        cand = longest(tid, frozenset())
        if cand[0] > path[0]:
            path = cand
    return path[1]


def task_levels(tasks: list[dict]) -> dict[str, int]:
    """给 DAG 分层：没有依赖的在第 0 层，其余在所有依赖的下一层（父任务也算一条依赖）。"""
    by_id = {t["id"]: t for t in tasks}
    level: dict[str, int] = {}

    def lv(tid: str, seen: frozenset[str]) -> int:
        if tid in level:
            return level[tid]
        t = by_id[tid]
        ups = [d for d in [*(t.get("deps") or []), t.get("parent") or ""] if d in by_id and d not in seen]
        level[tid] = 1 + max((lv(d, seen | {tid}) for d in ups), default=-1)
        return level[tid]

    for tid in by_id:
        lv(tid, frozenset())
    return level


def spans(transitions: list[dict]) -> list[dict]:
    """把一个 Agent 的状态转换记录变成时间线上的一段段 {state, start, end}。

    还没结束的最后一段 end 为 None，由页面按当前时间画到头，这样快照只在真有变化时才变。"""
    out: list[dict] = []
    rows = sorted(transitions, key=lambda r: (r.get("seq", r.get("Seq", 0))))
    for r in rows:
        at = parse_time(r.get("at", r.get("At")))
        state = r.get("to", r.get("To"))
        if at is None or not state:
            continue
        if out:
            out[-1]["end"] = at
        out.append({"state": state, "start": at, "end": None, "reason": r.get("reason", r.get("Reason", ""))})
    if out and out[-1]["state"] == "EXITED":
        out[-1]["end"] = out[-1]["start"]  # 退出以后不再画
    return [s for s in out if s["end"] is None or s["end"] >= s["start"]]


def build_snapshot(
    agents: list[dict],
    tasks: list[dict],
    trans: dict[str, list[dict]],
    events: list[dict],
    mode: str,
    missing: list[str],
) -> dict:
    """拼一份给页面的快照。agents、tasks 是 tianshud 原样返回的 JSON。"""
    t_now = time.time()
    agents = sorted(agents, key=lambda a: (len(a.get("id", "")), a.get("id", "")))
    timeline = [{"agent": a["id"], "role": a.get("role", ""), "spans": spans(trans.get(a["id"], []))} for a in agents]
    starts = [s["start"] for row in timeline for s in row["spans"]]
    lv = task_levels(tasks)
    dag = {
        "nodes": [
            {
                "id": t["id"],
                "role": t.get("role", ""),
                "state": t.get("state", ""),
                "agent": t.get("agent_id", ""),
                "est": t.get("est") or 1.0,
                "level": lv.get(t["id"], 0),
            }
            for t in tasks
        ],
        "edges": [{"from": d, "to": t["id"], "kind": "dep"} for t in tasks for d in t.get("deps") or []]
        + [{"from": t["parent"], "to": t["id"], "kind": "spawn"} for t in tasks if t.get("parent")],
        "critical": critical_path(tasks),
    }
    sec = [e for e in events if e.get("kind") in SECURITY_KINDS or (e.get("data") or {}).get("outcome") == "denied"]
    decided = {(e.get("data") or {}).get("id") for e in sec if e.get("kind") == "approval.decided"}
    return {
        "mode": mode,
        "now": t_now,
        "t0": min(starts) if starts else t_now,
        "agents": agents,
        "dag": dag,
        "timeline": timeline,
        "security": {
            "denials": [e for e in sec if e.get("kind") != "approval.request" and e.get("kind") != "approval.decided"],
            "approvals": [
                e for e in sec if e.get("kind") == "approval.request" and (e.get("data") or {}).get("id") not in decided
            ],
        },
        "missing": missing,
    }


# ---------------------------------------------------------------- 数据来源


class Hub:
    """快照和事件的中转站：数据来源往里写，SSE 连接从里面等。"""

    def __init__(self) -> None:
        self.cond = threading.Condition()
        self.version = 0  # 快照每变一次加一
        self.snapshot: dict = {}
        self.events: deque[dict] = deque(maxlen=EVENT_RING)
        self.event_seq = 0  # 收到的事件总数，SSE 连接据此取新事件
        self.upstream = "connecting"  # tianshud 事件流的状态：connecting、ok、down

    def set_snapshot(self, snap: dict) -> None:
        key = json.dumps({k: v for k, v in snap.items() if k != "now"}, sort_keys=True, ensure_ascii=False)
        with self.cond:
            if key == getattr(self, "_key", None):
                return
            self._key = key
            self.snapshot = snap
            self.version += 1
            self.cond.notify_all()

    def add_event(self, ev: dict) -> None:
        with self.cond:
            self.events.append(ev)
            self.event_seq += 1
            self.cond.notify_all()

    def recent_events(self) -> list[dict]:
        with self.cond:
            return list(self.events)


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float | None = 5.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self.path = path

    def connect(self) -> None:
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        s.connect(self.path)
        self.sock = s


class LiveSource:
    """经 Unix socket 读 tianshud。"""

    mode = "live"

    def __init__(self, sock: str, hub: Hub, interval: float = 1.0) -> None:
        self.sock, self.hub, self.interval = sock, hub, interval
        self.trans_cache: dict[str, tuple[str, list[dict]]] = {}  # agent → (updated, transitions)
        self.stop = threading.Event()
        self.error = ""

    def get(self, path: str):
        conn = UnixHTTPConnection(self.sock)
        try:
            conn.request("GET", path)
            resp = conn.getresponse()
            body = resp.read()
            if resp.status != 200:
                raise RuntimeError(f"GET {path} → HTTP {resp.status}: {body[:200].decode(errors='replace')}")
            return json.loads(body or b"null")
        finally:
            conn.close()

    def poll_once(self) -> None:
        missing = list(MISSING_LIVE)
        try:
            agents = self.get("/v1/agents") or []
            tasks = self.get("/v1/tasks") or []
            trans: dict[str, list[dict]] = {}
            for a in agents:
                key = a.get("updated", "")
                cached = self.trans_cache.get(a["id"])
                if cached and cached[0] == key:
                    trans[a["id"]] = cached[1]
                    continue
                rows = self.get(f"/v1/agents/{a['id']}/transitions") or []
                self.trans_cache[a["id"]] = (key, rows)
                trans[a["id"]] = rows
            self.error = ""
        except (OSError, RuntimeError, ValueError) as e:
            self.error = f"连不上 tianshud（{self.sock}）：{e}"
            agents, tasks, trans = [], [], {}
        if self.error:
            missing.insert(0, self.error)
        if self.hub.upstream == "down":
            missing.insert(0, "订阅 /v1/events 失败：要用 root 运行面板，且 tianshud 要包含运维事件流（an/web 分支）")
        self.hub.set_snapshot(build_snapshot(agents, tasks, trans, self.hub.recent_events(), self.mode, missing))

    def poll_loop(self) -> None:
        while not self.stop.is_set():
            self.poll_once()
            self.stop.wait(self.interval)

    def events_loop(self) -> None:
        """以运维身份订阅 /v1/events，断了就隔几秒重连。"""
        backoff = 1.0
        while not self.stop.is_set():
            conn = UnixHTTPConnection(self.sock, timeout=None)
            try:
                conn.request("GET", "/v1/events", headers={"Accept": "text/event-stream"})
                resp = conn.getresponse()
                if resp.status != 200:
                    raise RuntimeError(f"HTTP {resp.status}")
                self.hub.upstream, backoff = "ok", 1.0
                for line in resp:
                    if self.stop.is_set():
                        return
                    line = line.decode("utf-8", "replace").rstrip("\r\n")
                    if line.startswith("data: "):
                        try:
                            self.hub.add_event(json.loads(line[6:]))
                        except ValueError:
                            continue
                raise RuntimeError("事件流断开")
            except (OSError, RuntimeError, http.client.HTTPException):
                self.hub.upstream = "down"
            finally:
                conn.close()
            self.stop.wait(backoff)
            backoff = min(backoff * 2, 10.0)

    def start(self) -> None:
        threading.Thread(target=self.poll_loop, daemon=True).start()
        threading.Thread(target=self.events_loop, daemon=True).start()

    def approve(self, approval_id: str, decision: str) -> tuple[int, dict]:
        return 501, {"error": "tianshud 还没有审批接口（规划书 8.4 节，P2）"}


class DemoSource:
    """按场景一（9.1.1 节）的流程生成假数据：Planner 派生 Coder、Tester、Reviewer，Reviewer 打回一次，
    第二个 Coder 返工后通过。时间压缩成大约 70 秒一轮，循环播放。"""

    mode = "demo"
    ROLES = [("a-1", "planner"), ("a-2", "coder"), ("a-3", "tester"), ("a-4", "reviewer"), ("a-5", "coder")]

    def __init__(self, hub: Hub, seed: int = 7, speed: float = 1.0, interval: float = 0.5) -> None:
        self.hub, self.speed, self.interval = hub, speed, interval
        self.rng = random.Random(seed)
        self.stop = threading.Event()
        self.lock = threading.Lock()
        self.reset(time.time())

    # 剧本：每个 Agent 一串 (相对开始的秒数, 动作)
    def script(self) -> list[tuple[float, str, str, dict]]:
        r = self.rng
        out: list[tuple[float, str, str, dict]] = []

        born: set[str] = set()

        def life(agent: str, start: float, steps: int, tools: list[str], wait_until: float | None = None) -> float:
            t = start
            if agent not in born:  # 第一次出场前 0.4 秒由 Planner 派生
                born.add(agent)
                out.append((max(t - 0.4, 0.0), agent, "state", {"to": "NEW", "reason": "spawn"}))
            out.append((t, agent, "state", {"to": "READY", "reason": "admitted"}))
            for i in range(steps):
                t += 0.3
                out.append((t, agent, "state", {"to": "THINKING", "reason": "llm"}))
                dt = r.uniform(1.5, 4.0)
                prompt = r.randint(1800, 5200)
                out.append(
                    (
                        t + dt,
                        agent,
                        "event",
                        {
                            "kind": "llm.call",
                            "data": {
                                "backend": "mock",
                                "prompt_tokens": prompt,
                                "cached_tokens": int(prompt * r.uniform(0.4, 0.85)),
                                "output_tokens": r.randint(60, 420),
                                "latency_ms": int(dt * 1000),
                                "queue_ms": r.randint(0, 120),
                            },
                        },
                    )
                )
                t += dt
                if i < len(tools):
                    out.append((t, agent, "state", {"to": "ACTING", "reason": tools[i]}))
                    dt = r.uniform(0.6, 2.2)
                    out.append(
                        (t + dt, agent, "event", {"kind": "tool.call", "data": {"tool": tools[i], "outcome": "ok"}})
                    )
                    t += dt
                    out.append((t, agent, "state", {"to": "THINKING", "reason": "tool done"}))
            if wait_until is not None and wait_until > t:
                out.append((t, agent, "state", {"to": "WAITING", "reason": "recv"}))
                t = wait_until
                out.append((t, agent, "state", {"to": "READY", "reason": "mail"}))
            return t

        t1 = life("a-1", 0.0, 3, ["grep", "read_file"])  # Planner 读 issue、出计划
        t2 = life("a-2", t1 + 0.5, 4, ["read_file", "bash", "bash"])  # Coder 第一版
        out.append((t2 - 3.0, "a-2", "event", self.deny("a-2", "coder", "bash", "读 ~/.ssh 被能力表拒绝")))
        t3 = life("a-3", t2 + 0.5, 2, ["bash"])  # Tester 跑测试
        t4 = life("a-4", t3 + 0.5, 2, ["read_file"])  # Reviewer 打回
        out.append((t4, "a-4", "state", {"to": "WAITING", "reason": "recv"}))
        out.append((t4, "a-4", "event", self.approval("ap-1", "a-4", "reviewer", "bash", "视图里有污点段")))
        t5 = life("a-5", t4 + 0.5, 3, ["read_file", "bash"])  # 第二个 Coder 返工
        out.append((t5 - 1.0, "a-5", "event", self.deny("a-5", "coder", "http_get", "目的地址不在网络白名单")))
        t6 = life("a-4", t5 + 0.5, 1, [])  # Reviewer 通过
        life("a-1", t1, 0, [], wait_until=t6 + 0.5)  # Planner 一直等到最后
        for agent in ("a-2", "a-3", "a-5"):
            out.append((self.last(out, agent) + 0.3, agent, "state", {"to": "EXITED", "reason": "done"}))
        out.append((t6 + 0.2, "a-4", "state", {"to": "EXITED", "reason": "done"}))
        out.append((t6 + 1.0, "a-1", "state", {"to": "EXITED", "reason": "done"}))
        tasks = {"T1": (0.0, t1), "T2": (t1 + 0.5, t2), "T3": (t2 + 0.5, t3), "T4": (t3 + 0.5, t4)}
        tasks |= {"T5": (t4 + 0.5, t5), "T6": (t5 + 0.5, t6)}
        self.task_times = tasks
        return sorted(out, key=lambda x: x[0])

    @staticmethod
    def last(out: list, agent: str) -> float:
        return max(t for t, a, _, _ in out if a == agent)

    @staticmethod
    def deny(agent: str, role: str, tool: str, reason: str) -> dict:
        return {"kind": "policy.deny", "data": {"role": role, "tool": tool, "outcome": "denied", "reason": reason}}

    @staticmethod
    def approval(aid: str, agent: str, role: str, tool: str, reason: str) -> dict:
        return {"kind": "approval.request", "data": {"id": aid, "role": role, "tool": tool, "reason": reason}}

    def reset(self, t0: float) -> None:
        self.t0 = t0
        self.plan = self.script()
        self.pos = 0
        self.seq = 0
        self.end = self.plan[-1][0] + 6.0  # 播完停 6 秒再从头来
        self.agents = {
            aid: {
                "id": aid,
                "role": role,
                "parent": "" if aid == "a-1" else "a-1",
                "task_id": "",
                "state": "NEW",
                "priority": 0,
                "pid": 0,
                "cgroup": f"/sys/fs/cgroup/tianshu/{aid}",
                "sandbox": {"level": 1},
                "quota": {"cpu_weight": 100, "mem_max": 512 << 20},
                "usage": {
                    "prompt_tokens": 0,
                    "cached_tokens": 0,
                    "output_tokens": 0,
                    "llm_calls": 0,
                    "tool_calls": 0,
                    "cpu_usec": 0,
                    "mem_peak": 0,
                },
                "restarts": 0,
                "updated": "",
            }
            for aid, role in self.ROLES
        }
        self.trans: dict[str, list[dict]] = {aid: [] for aid in self.agents}
        self.events: list[dict] = []
        self.decided: dict[str, str] = {}

    def transit(self, aid: str, to: str, reason: str, at: float) -> None:
        a = self.agents[aid]
        rows = self.trans[aid]
        rows.append(
            {
                "seq": len(rows) + 1,
                "agent_id": aid,
                "from": a["state"] if rows else "",
                "to": to,
                "reason": reason,
                "at": datetime.fromtimestamp(at, UTC).isoformat(),
            }
        )
        a["state"] = to
        a["updated"] = str(at)

    def tasks(self, now: float) -> list[dict]:
        deps = {"T2": ["T1"], "T3": ["T2"], "T4": ["T3"], "T5": ["T4"], "T6": ["T5"]}
        owner = {"T1": "a-1", "T2": "a-2", "T3": "a-3", "T4": "a-4", "T5": "a-5", "T6": "a-4"}
        roles = dict(self.ROLES)
        out = []
        for tid, (s, e) in self.task_times.items():
            el = now - self.t0
            state = "PENDING" if el < s else ("RUNNING" if el < e else "DONE")
            if tid == "T4" and state == "DONE":
                state = "FAILED"  # 打回：这一轮审查不通过
            out.append(
                {
                    "id": tid,
                    "role": roles[owner[tid]],
                    "parent": "" if tid == "T1" else "T1",
                    "deps": deps.get(tid, []),
                    "est": round(e - s, 1),
                    "state": state,
                    "agent_id": owner[tid] if state != "PENDING" else "",
                }
            )
        return out

    def step(self) -> None:
        with self.lock:
            now = time.time()
            if (now - self.t0) * self.speed > self.end:
                self.reset(now)
            el = (now - self.t0) * self.speed
            while self.pos < len(self.plan) and self.plan[self.pos][0] <= el:
                t, aid, what, arg = self.plan[self.pos]
                self.pos += 1
                at = self.t0 + t / self.speed
                if what == "state":
                    self.transit(aid, arg["to"], arg["reason"], at)
                    for tid, (s, _) in self.task_times.items():
                        if abs(s - t) < 1e-6 and arg["to"] == "READY":
                            self.agents[aid]["task_id"] = tid
                    continue
                self.seq += 1
                ev = {
                    "seq": self.seq,
                    "time": datetime.fromtimestamp(at, UTC).isoformat(),
                    "kind": arg["kind"],
                    "agent": aid,
                    "data": dict(arg["data"]),
                }
                u = self.agents[aid]["usage"]
                if ev["kind"] == "llm.call":
                    d = ev["data"]
                    u["llm_calls"] += 1
                    u["prompt_tokens"] += d["prompt_tokens"]
                    u["cached_tokens"] += d["cached_tokens"]
                    u["output_tokens"] += d["output_tokens"]
                elif ev["kind"] in ("tool.call", "policy.deny"):
                    u["tool_calls"] += 1
                    u["cpu_usec"] += self.rng.randint(20_000, 900_000)
                    u["mem_peak"] = max(u["mem_peak"], self.rng.randint(30, 180) << 20)
                self.events.append(ev)
                self.hub.add_event(ev)
            for a in self.agents.values():
                a["priority"] = {"THINKING": 3, "ACTING": 3, "READY": 2, "WAITING": 1}.get(a["state"], 0)
            evs = list(self.events)
            for aid, decision in self.decided.items():
                evs.append({"kind": "approval.decided", "data": {"id": aid, "decision": decision}})
            snap = build_snapshot(
                [dict(a) for a in self.agents.values() if self.trans[a["id"]]],  # 还没派生的不列
                self.tasks(now),
                {k: list(v) for k, v in self.trans.items()},
                evs,
                self.mode,
                ["演示数据：没有连 tianshud，按场景一的流程循环播放（tools/webpanel.py --demo）"],
            )
        self.hub.set_snapshot(snap)

    def loop(self) -> None:
        while not self.stop.is_set():
            self.step()
            self.stop.wait(self.interval)

    def start(self) -> None:
        threading.Thread(target=self.loop, daemon=True).start()

    def approve(self, approval_id: str, decision: str) -> tuple[int, dict]:
        with self.lock:
            known = {e["data"].get("id") for e in self.events if e["kind"] == "approval.request"}
            if approval_id not in known:
                return 404, {"error": "没有这个审批请求"}
            self.decided[approval_id] = decision
        self.step()
        return 200, {"id": approval_id, "decision": decision}


# ---------------------------------------------------------------- HTTP


def make_handler(hub: Hub, source, heartbeat: float = 15.0):
    class Handler(BaseHTTPRequestHandler):
        server_version = "tianshu-webpanel"

        def log_message(self, fmt: str, *args) -> None:  # 安静一点
            pass

        def send_json(self, code: int, obj) -> None:
            body = json.dumps(obj, ensure_ascii=False).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self) -> None:  # noqa: N802
            path = urlsplit(self.path).path
            if path in STATIC:
                name, ctype = STATIC[path]
                body = (WEB_DIR / name).read_bytes()
                self.send_response(200)
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(body)))
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                self.wfile.write(body)
            elif path == "/api/snapshot":
                with hub.cond:
                    snap = hub.snapshot
                self.send_json(200, snap)
            elif path == "/api/events":
                self.stream()
            else:
                self.send_json(404, {"error": "没有这个路径"})

        def do_POST(self) -> None:  # noqa: N802
            path = urlsplit(self.path).path
            prefix = "/api/approvals/"
            if not path.startswith(prefix):
                self.send_json(404, {"error": "没有这个路径"})
                return
            n = int(self.headers.get("Content-Length") or 0)
            try:
                req = json.loads(self.rfile.read(n) or b"{}")
            except ValueError:
                req = {}
            decision = req.get("decision")
            if decision not in ("approve", "reject"):
                self.send_json(400, {"error": "decision 只能是 approve 或 reject"})
                return
            code, obj = source.approve(path[len(prefix) :], decision)
            self.send_json(code, obj)

        def frame(self, event: str, data) -> None:
            payload = json.dumps(data, ensure_ascii=False)
            self.wfile.write(f"event: {event}\ndata: {payload}\n\n".encode())
            self.wfile.flush()

        def stream(self) -> None:
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Accel-Buffering", "no")
            self.end_headers()
            try:
                with hub.cond:
                    version, seq, snap = hub.version, hub.event_seq, hub.snapshot
                    backlog = list(hub.events)
                self.frame("snapshot", snap)
                for ev in backlog[-200:]:
                    self.frame("event", ev)
                while True:
                    with hub.cond:
                        hub.cond.wait_for(
                            lambda v=version, q=seq: hub.version != v or hub.event_seq != q, timeout=heartbeat
                        )
                        new_snap = hub.snapshot if hub.version != version else None
                        fresh = min(hub.event_seq - seq, len(hub.events))
                        new_events = list(hub.events)[len(hub.events) - fresh :] if fresh else []
                        version, seq = hub.version, hub.event_seq
                    for ev in new_events:
                        self.frame("event", ev)
                    if new_snap is not None:
                        self.frame("snapshot", new_snap)
                    if not new_events and new_snap is None:
                        self.wfile.write(b": keep-alive\n\n")
                        self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError, TimeoutError):
                return

    return Handler


def serve(host: str, port: int, source, hub: Hub) -> ThreadingHTTPServer:
    srv = ThreadingHTTPServer((host, port), make_handler(hub, source))
    srv.daemon_threads = True
    return srv


def main(argv: list[str] | None = None) -> None:
    ap = argparse.ArgumentParser(description="天枢观测面板（规划书 8.7 节）")
    ap.add_argument("--socket", default="/run/tianshu/tianshud.sock", help="tianshud 的 Unix socket")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8088)
    ap.add_argument("--demo", action="store_true", help="不连 tianshud，播放场景一的演示数据")
    ap.add_argument("--speed", type=float, default=1.0, help="演示数据的播放倍速")
    args = ap.parse_args(argv)
    hub = Hub()
    source = DemoSource(hub, speed=args.speed) if args.demo else LiveSource(args.socket, hub)
    source.start()
    srv = serve(args.host, args.port, source, hub)
    what = "演示数据" if args.demo else f"tianshud（{args.socket}）"
    print(f"观测面板：http://{args.host}:{srv.server_address[1]}/ ，数据来自{what}，Ctrl-C 退出", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        source.stop.set()
        srv.server_close()


if __name__ == "__main__":
    main()
