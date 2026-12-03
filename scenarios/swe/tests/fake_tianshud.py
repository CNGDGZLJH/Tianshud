"""假的 tianshud：只为场景一、场景三的测试和演示，在 Unix socket 上实现场景用到的那部分接口。

真的 tianshud 还没接通 /llm、/ctx、bash 等工具和「任务启动 Agent 程序」之前，用它把
run.py 和四个角色从头到尾跑通，检查角色之间的协作和剧本。它**不是** tianshud 的替代品：
没有 cgroup、没有沙箱、不检查调用方身份，工具直接在工作目录里用子进程执行。

和真 tianshud 一致的地方（照 internal/api 和表 2.1）：路由、请求体字段、错误码
（工具失败 500、黑板版本冲突 409、recv 超时 408、wait 超时 408、未实现 501），
ACB 和任务的 JSON 字段名。场景一需要、真 tianshud 还没有的约定，见 scenarios/swe/README.md
的「接入 tianshud 还差什么」。

任务依赖（场景三用）：带 deps 的任务先是 PENDING，依赖全部 DONE 才启动；依赖失败的任务一直
PENDING（真 tianshud 的调度器也不会启动它）。没有准入和优先级，依赖满足就立刻启动。

用法（演示）：python3 scenarios/swe/tests/fake_tianshud.py --sock /tmp/ts.sock --llm http://127.0.0.1:8900/v1
负责人：安南。
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import socketserver
import subprocess
import threading
import time
import urllib.parse
import urllib.request
from collections import deque
from http.server import BaseHTTPRequestHandler
from pathlib import Path

TOOL_TIMEOUT_S = 120


class HTTPError(Exception):
    def __init__(self, status: int, msg: str, extra: dict | None = None):
        super().__init__(msg)
        self.status, self.msg, self.extra = status, msg, extra or {}


class State:
    """守护进程的全部状态，一把锁加一个条件变量。"""

    def __init__(self, sock: str, llm_url: str, log_dir: Path):
        self.sock, self.llm_url, self.log_dir = sock, llm_url.rstrip("/"), log_dir
        self.cv = threading.Condition()
        self.agents: dict[str, dict] = {}
        self.procs: dict[str, subprocess.Popen] = {}
        self.workdir: dict[str, str] = {}
        self.tasks: dict[str, dict] = {}
        self.segments: dict[str, dict] = {}
        self.views: dict[str, list[str]] = {}
        self.boxes: dict[str, deque] = {}
        self.subs: dict[str, set] = {}
        self.board: dict[str, tuple] = {}
        self.transitions: list[tuple[str, str, str, str]] = []
        self.starts: dict[str, tuple[str, list[str], str]] = {}  # 还没启动的任务：(角色, argv, 工作目录)
        self.seq = 0
        self.fail_tool = None  # 测试注入：fail_tool(name, args) 返回 (状态码, 原因) 时这次工具调用失败

    def next(self, prefix: str) -> str:
        self.seq += 1
        return f"{prefix}{self.seq}"

    # ---- 生命周期 ----

    def transit(self, aid: str, to: str, reason: str) -> None:
        a = self.agents[aid]
        if a["state"] != to:
            self.transitions.append((aid, a["state"], to, reason))
            a["state"], a["updated"] = to, time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
            self.cv.notify_all()

    def spawn(self, role: str, argv: list[str], parent: str = "", task_id: str = "", workdir: str = "") -> dict:
        if not argv:
            raise HTTPError(400, "cmd/program is required")
        with self.cv:
            if parent and parent not in self.agents:
                raise HTTPError(409, f"spawn: parent {parent} not found")
            aid = self.next("a-")
            wd = workdir or self.workdir.get(parent, "") or os.getcwd()
            now = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
            self.agents[aid] = {
                "id": aid,
                "parent": parent,
                "role": role,
                "task_id": task_id,
                "state": "NEW",
                "created": now,
                "updated": now,
                "pid": 0,
                "cmdline": argv,
                "policy": role,
                "usage": {"prompt_tokens": 0, "cached_tokens": 0, "output_tokens": 0, "llm_calls": 0, "tool_calls": 0},
                "restarts": 0,
                "exit_code": 0,
                "exit_reason": "",
            }
            self.workdir[aid], self.views[aid], self.boxes[aid] = wd, [], deque()
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}  # 见 validate.git_env
            env.update(TIANSHU_SOCK=self.sock, TIANSHU_AGENT_ID=aid)
            log = open(self.log_dir / f"{aid}-{role}.log", "wb")  # 子进程退出后在 _watch 里关闭
            p = subprocess.Popen(argv, cwd=wd, env=env, stdout=log, stderr=subprocess.STDOUT)
            self.agents[aid]["pid"], self.procs[aid] = p.pid, p
            self.transit(aid, "READY", "spawn")
        threading.Thread(target=self._watch, args=(aid, p, log), daemon=True).start()
        return dict(self.agents[aid])

    def _watch(self, aid: str, p: subprocess.Popen, log) -> None:
        code = p.wait()
        log.close()
        with self.cv:
            a = self.agents[aid]
            a["exit_code"] = code
            a["exit_reason"] = "done" if code == 0 else "crash"
            self.transit(aid, "EXITED" if code == 0 else "FAILED", a["exit_reason"])
            for t in self.tasks.values():
                # agent_id 可能还没回填（进程退得太快），按 Agent 的 task_id 认
                mine = t.get("agent_id") == aid or (not t.get("agent_id") and t["id"] == a["task_id"])
                if mine and t["state"] == "RUNNING":
                    t["state"] = "DONE" if code == 0 else "FAILED"
            self.cv.notify_all()
        self.start_ready()

    def start_ready(self) -> None:
        """启动依赖都已 DONE 的 PENDING 任务；启动的任务结束后会再调一次。"""
        while True:
            with self.cv:
                ready = [
                    tid
                    for tid, t in self.tasks.items()
                    if t["state"] == "PENDING"
                    and all(self.tasks.get(d, {}).get("state") == "DONE" for d in t.get("deps") or [])
                ]
                for tid in ready:
                    self.tasks[tid]["state"] = "RUNNING"
            if not ready:
                return
            for tid in ready:
                role, argv, wd = self.starts.pop(tid)
                try:
                    a = self.spawn(role, argv, task_id=tid, workdir=wd)
                except HTTPError:
                    with self.cv:
                        self.tasks[tid]["state"] = "FAILED"
                        self.cv.notify_all()
                    continue
                with self.cv:
                    self.tasks[tid]["agent_id"] = a["id"]

    def kill_all(self) -> None:
        for p in list(self.procs.values()):
            if p.poll() is None:
                p.kill()

    # ---- 上下文 ----

    def new_segment(self, owner: str, role: str, content: str) -> str:
        sid = "seg:" + hashlib.sha256(f"{owner}\0{role}\0{content}\0{self.next('')}".encode()).hexdigest()[:12]
        self.segments[sid] = {"id": sid, "role": role, "content": content, "owner": owner}
        return sid

    def messages(self, aid: str) -> list[dict]:
        return [{"role": self.segments[s]["role"], "content": self.segments[s]["content"]} for s in self.views[aid]]


def parse_reply(content: str):
    """回复是 JSON 对象 {"tool": 名字, "args": {...}} 时视为工具调用（和 an/gateway 对齐前的临时约定）。"""
    try:
        obj = json.loads(content)
    except ValueError:
        return None
    if isinstance(obj, dict) and isinstance(obj.get("tool"), str):
        return {"name": obj["tool"], "args": obj.get("args") or {}}
    return None


def run_tool(workdir: str, name: str, args: dict) -> str:
    """在工作目录里执行工具，返回输出；失败抛 HTTPError（和真 tianshud 一样：非零退出返回 500）。"""
    root = Path(workdir).resolve()

    def inside(rel: str) -> Path:
        p = (root / rel).resolve()
        if p != root and root not in p.parents:
            raise HTTPError(403, "路径不在仓库里")
        return p

    try:
        if name == "read_file":
            return inside(args["path"]).read_text(encoding="utf-8")
        if name == "list_dir":
            return "\n".join(
                sorted(x.name + ("/" if x.is_dir() else "") for x in inside(args.get("path", ".")).iterdir())
            )
        if name in ("grep", "bash"):
            if name == "grep":
                inside(args.get("path", "."))
                argv = ["grep", "-rn", "-F", "--include=*.py", args["pattern"], args.get("path", ".")]
            else:
                argv = ["bash", "-c", args["cmd"]]
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            r = subprocess.run(argv, cwd=root, env=env, capture_output=True, text=True, timeout=TOOL_TIMEOUT_S)
            if r.returncode != 0:
                raise HTTPError(500, "工具执行失败")
            return r.stdout
    except (KeyError, TypeError) as e:
        raise HTTPError(400, f"工具参数无效：{e}") from e
    except OSError as e:
        raise HTTPError(500, f"工具执行失败：{e}") from e
    except subprocess.TimeoutExpired as e:
        raise HTTPError(504, "工具执行超时") from e
    raise HTTPError(403, f"工具 {name} 不在能力表里")


class Handler(BaseHTTPRequestHandler):
    st: State  # 由 make_server 设置

    def address_string(self):
        return "unix"

    def log_message(self, *a):
        pass

    def _reply(self, code: int, obj) -> None:
        data = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _dispatch(self, method: str) -> None:
        url = urllib.parse.urlsplit(self.path)
        q = dict(urllib.parse.parse_qsl(url.query))
        parts = url.path.strip("/").split("/")
        n = int(self.headers.get("Content-Length") or 0)
        try:
            body = json.loads(self.rfile.read(n)) if n else {}
            code, obj = self.route(method, parts, q, body, self.headers.get("X-Agent-Id") or "")
        except HTTPError as e:
            code, obj = e.status, {"error": e.msg, "path": f"{method} {url.path}", **e.extra}
        except ValueError as e:
            code, obj = 400, {"error": str(e)}
        self._reply(code, obj)

    def do_GET(self):  # noqa: N802
        self._dispatch("GET")

    def do_POST(self):  # noqa: N802
        self._dispatch("POST")

    def do_PUT(self):  # noqa: N802
        self._dispatch("PUT")

    def route(self, method, parts, q, body, caller):
        st = self.st
        if parts[:1] != ["v1"]:
            raise HTTPError(404, "not found")
        p = parts[1:]
        match method, p:
            case "POST", ["tasks"]:
                return 201, self.create_task(body)
            case "GET", ["tasks", tid]:
                with st.cv:
                    if tid not in st.tasks:
                        raise HTTPError(404, "task not found")
                    return 200, dict(st.tasks[tid])
            case "GET", ["agents"]:
                with st.cv:
                    return 200, [dict(a) for a in st.agents.values()]
            case "POST", ["agents"]:
                argv = body.get("cmd") or body.get("program") or []
                return 201, st.spawn(body.get("role", ""), argv, parent=body.get("parent", ""))
            case "GET", ["agents", aid]:
                return 200, dict(self.agent(aid))
            case "GET", ["agents", aid, "wait"]:
                return 200, self.wait(aid, float(q.get("timeout_s", 30)))
            case "POST", ["agents", aid, "llm"]:
                return 200, self.llm(aid, body or {})
            case "POST", ["agents", aid, "tool"]:
                return 200, self.tool(aid, body)
            case "POST", ["agents", aid, "ctx"]:
                with st.cv:
                    self.agent(aid)
                    if body.get("op") != "map":
                        raise HTTPError(501, "假 tianshud 只实现 map")
                    for ref in body.get("refs") or []:
                        if ref not in st.segments:
                            raise HTTPError(404, f"段 {ref} 不存在")
                        st.views[aid].append(ref)
                    return 200, {"version": len(st.views[aid])}
            case "POST", ["ctx", "segments"]:
                with st.cv:
                    return 201, {"id": st.new_segment(caller, body.get("role", "user"), body.get("content", ""))}
            case "GET", ["ctx", "segments", sid]:
                with st.cv:
                    if sid not in st.segments:
                        raise HTTPError(404, "段不存在")
                    return 200, st.segments[sid]
            case "POST", ["bus", "send"]:
                with st.cv:
                    if not body.get("to"):
                        raise HTTPError(400, "bus: 点对点消息缺少 to")
                    body.setdefault("id", "")
                    body["id"] = body["id"] or st.next("m-")
                    st.boxes.setdefault(body["to"], deque()).append(body)
                    st.cv.notify_all()
                    return 200, body
            case "POST", ["bus", "publish"]:
                with st.cv:
                    body["id"] = body.get("id") or st.next("m-")
                    for a in st.subs.get(body.get("topic", ""), ()):
                        st.boxes.setdefault(a, deque()).append(body)
                    st.cv.notify_all()
                    return 200, body
            case "POST", ["bus", "subscribe"]:
                with st.cv:
                    st.subs.setdefault(body["topic"], set()).add(body["agent"])
                    return 200, {"ok": True}
            case "GET", ["bus", "recv"]:
                return 200, self.recv(q["agent"], float(q.get("timeout_s", 30)))
            case "GET", ["board", key]:
                with st.cv:
                    if key not in st.board:
                        raise HTTPError(404, "黑板键不存在")
                    v, ver = st.board[key]
                    return 200, {"value": v, "version": ver}
            case "PUT", ["board", key]:
                with st.cv:
                    cur = st.board.get(key, (None, 0))[1]
                    if body.get("version", 0) != cur:
                        raise HTTPError(409, "版本号不匹配", {"version": cur})
                    st.board[key] = (body.get("value"), cur + 1)
                    return 200, {"version": cur + 1}
        raise HTTPError(501, "未实现")

    def agent(self, aid: str) -> dict:
        if aid not in self.st.agents:
            raise HTTPError(404, "agent not found")
        return self.st.agents[aid]

    def create_task(self, body: dict) -> dict:
        st = self.st
        with st.cv:
            tid = body.get("id") or st.next("t-")
            if tid in st.tasks:
                raise HTTPError(409, f"task {tid} exists")
            for d in body.get("deps") or []:
                if d not in st.tasks:
                    raise HTTPError(400, f"unknown dep {d}")
            argv = body.get("program") or []
            if not argv:
                raise HTTPError(400, "cmd/program is required")
            t = {k: body.get(k) for k in ("role", "prompt", "deps", "parent")}
            t.update(id=tid, state="PENDING", agent_id="")
            st.tasks[tid] = t
            st.starts[tid] = (body.get("role", ""), argv, body.get("workdir", ""))
        st.start_ready()
        with st.cv:
            return dict(t)

    def wait(self, aid: str, timeout: float) -> dict:
        st = self.st
        deadline = time.monotonic() + timeout
        with st.cv:
            while self.agent(aid)["state"] not in ("EXITED", "FAILED"):
                left = deadline - time.monotonic()
                if left <= 0:
                    raise HTTPError(408, "timeout")
                st.cv.wait(left)
            return dict(st.agents[aid])

    def recv(self, aid: str, timeout: float) -> dict:
        st = self.st
        deadline = time.monotonic() + timeout
        with st.cv:
            box = st.boxes.setdefault(aid, deque())
            if not box:
                st.transit(aid, "WAITING", "bus-recv")
            while not box:
                left = deadline - time.monotonic()
                if left <= 0:
                    st.transit(aid, "READY", "bus-wake")
                    raise HTTPError(408, "等待消息超时或取消")
                st.cv.wait(left)
            st.transit(aid, "READY", "bus-wake")
            return box.popleft()

    def llm(self, aid: str, body: dict) -> dict:
        st = self.st
        with st.cv:
            self.agent(aid)
            st.transit(aid, "THINKING", "llm")
            for m in body.get("messages") or []:  # 新消息先追加进视图（和真 tianshud 一样）
                st.views[aid].append(st.new_segment(aid, m["role"], m["content"]))
            msgs = st.messages(aid)
        req = urllib.request.Request(
            st.llm_url + "/chat/completions",
            data=json.dumps({"model": "mock", "messages": msgs}, ensure_ascii=False).encode(),
            headers={"Content-Type": "application/json"},
        )
        with urllib.request.urlopen(req, timeout=120) as r:
            resp = json.loads(r.read())
        content = resp["choices"][0]["message"]["content"]
        usage = resp.get("usage") or {}
        with st.cv:
            u = st.agents[aid]["usage"]
            u["prompt_tokens"] += usage.get("prompt_tokens", 0)
            u["cached_tokens"] += usage.get("prompt_cache_hit_tokens", 0)
            u["output_tokens"] += usage.get("completion_tokens", 0)
            u["llm_calls"] += 1
            st.views[aid].append(st.new_segment(aid, "assistant", content))  # 回复追加进视图
            st.transit(aid, "READY", "llm-done")
        tc = parse_reply(content)
        return {"text": "" if tc else content, "tool_call": tc, "usage": usage}

    def tool(self, aid: str, body: dict) -> dict:
        st = self.st
        with st.cv:
            self.agent(aid)
            st.transit(aid, "ACTING", "tool")
            st.agents[aid]["usage"]["tool_calls"] += 1
            wd = st.workdir[aid]
            fail = st.fail_tool and st.fail_tool(body.get("name", ""), body.get("args") or {})
        if fail:
            with st.cv:
                st.transit(aid, "READY", "tool-done")
            raise HTTPError(*fail)
        try:
            out = run_tool(wd, body.get("name", ""), body.get("args") or {})
        finally:
            with st.cv:
                st.transit(aid, "READY", "tool-done")
        with st.cv:
            return {"handle": st.new_segment(aid, "tool", out)}


class UnixServer(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


def make_server(sock: str, llm_url: str, log_dir: Path) -> tuple[UnixServer, State]:
    """建一个服务（不启动）。"""
    st = State(sock, llm_url, log_dir)
    handler = type("BoundHandler", (Handler,), {"st": st})
    if os.path.exists(sock):
        os.remove(sock)
    return UnixServer(sock, handler), st


def main() -> None:
    ap = argparse.ArgumentParser(description="场景一测试用的假 tianshud")
    ap.add_argument("--sock", required=True)
    ap.add_argument("--llm", default="http://127.0.0.1:8900/v1", help="模拟模型服务的地址")
    ap.add_argument("--logs", default="run/fake-tianshud", help="Agent 输出的日志目录")
    a = ap.parse_args()
    Path(a.logs).mkdir(parents=True, exist_ok=True)
    srv, st = make_server(a.sock, a.llm, Path(a.logs))
    print(f"假 tianshud 监听 {a.sock}", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        st.kill_all()


if __name__ == "__main__":
    main()
