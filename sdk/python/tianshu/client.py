"""tianshud 的客户端：Unix socket 上的 HTTP 加 JSON。只用标准库。

接口照规划书代码 3.2：

    rt = tianshu.connect()        # 读环境变量 TIANSHU_SOCK 和 TIANSHU_AGENT_ID
    me = rt.self()                # 自己的 ACB
    task = me.task()              # 调度器分给我的任务
    ctx = me.context()            # 自己的上下文视图
    ctx.append("user", task.prompt)
    reply = me.llm(ctx, tools=["bash", "read_file", "write_file"])
    if reply.tool_call is None:
        me.exit(result=reply.text)
    res = me.tool(reply.tool_call.name, **reply.tool_call.args)
    ctx.append_tool_result(res)   # 大结果只放句柄，见第 6 章
    child = me.spawn(role="tester", inherit_ctx=True, deps=[task.id])
    child.wait()

每个方法对应表 2.1 的哪个接口写在方法的说明里。请求体和响应体的字段在接口冻结时定稿，
这里先按规划书正文的描述来写，定稿后照 docs/api.md 改。
"""

from __future__ import annotations

import http.client
import json
import os
import socket
import sys
from dataclasses import dataclass, field
from typing import Any

DEFAULT_SOCK = "/run/tianshu/tianshud.sock"


class TianshuError(Exception):
    """tianshud 返回了错误。"""

    def __init__(self, status: int, message: str, path: str = ""):
        super().__init__(f"{status} {message} ({path})" if path else f"{status} {message}")
        self.status, self.message, self.path = status, message, path


class DaemonNotImplementedError(TianshuError):
    """tianshud 还没实现这个接口（HTTP 501）。"""


class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float):
        super().__init__("tianshud", timeout=timeout)
        self._path = path

    def connect(self):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        s.connect(self._path)
        self.sock = s


class Client:
    """底层客户端：一次请求一个连接。每个请求都带 X-Agent-Id 头（2.5 节）。"""

    def __init__(self, sock: str | None = None, agent_id: str | None = None, timeout: float = 600):
        self.sock = sock or os.environ.get("TIANSHU_SOCK") or DEFAULT_SOCK
        self.agent_id = agent_id if agent_id is not None else os.environ.get("TIANSHU_AGENT_ID", "")
        self.timeout = timeout

    def request(self, method: str, path: str, body: Any = None) -> Any:
        conn = _UnixHTTPConnection(self.sock, self.timeout)
        try:
            headers = {"Content-Type": "application/json", "X-Agent-Id": self.agent_id}
            data = None if body is None else json.dumps(body, ensure_ascii=False).encode()
            conn.request(method, path, body=data, headers=headers)
            resp = conn.getresponse()
            raw = resp.read()
        finally:
            conn.close()
        payload = json.loads(raw) if raw else None
        if resp.status >= 400:
            msg = payload.get("error", "") if isinstance(payload, dict) else raw.decode(errors="replace")
            cls = DaemonNotImplementedError if resp.status == 501 else TianshuError
            raise cls(resp.status, msg, f"{method} {path}")
        return payload


@dataclass
class Task:
    """调度器分给 Agent 的任务（定义 4.1）。"""

    id: str
    prompt: str = ""
    role: str = ""
    deps: list[str] = field(default_factory=list)
    ctx_refs: list[str] = field(default_factory=list)


@dataclass
class ToolCall:
    """模型要求的一次工具调用。"""

    name: str
    args: dict = field(default_factory=dict)


@dataclass
class Reply:
    """一次模型调用的回复。tool_call 为 None 表示模型不再调用工具。"""

    text: str = ""
    tool_call: ToolCall | None = None
    usage: dict = field(default_factory=dict)


class Context:
    """Agent 的上下文视图（第 6 章）。追加内容时先新建段，再映射进视图，正文只存一份。"""

    def __init__(self, agent: Agent):
        self.agent = agent

    def append(self, role: str, content: str) -> str:
        """新建一个段（POST /v1/ctx/segments）并映射进自己的视图（POST /v1/agents/{id}/ctx），返回段 ID。"""
        seg = self.agent.client.request("POST", "/v1/ctx/segments", {"role": role, "content": content})
        self.map([seg["id"]])
        return seg["id"]

    def append_tool_result(self, res: dict) -> None:
        """把工具结果映射进视图。大结果在 tianshud 那边已经存成段，这里只传句柄（6.5 节）。"""
        self.map([res["handle"]])

    def map(self, refs: list[str]) -> None:
        """把别人发来的段句柄映射进自己的视图（POST /v1/agents/{id}/ctx）。"""
        self.agent.client.request("POST", f"/v1/agents/{self.agent.id}/ctx", {"op": "map", "refs": refs})


class Agent:
    """一个 Agent 的句柄。"""

    def __init__(self, client: Client, agent_id: str):
        self.client, self.id = client, agent_id

    def acb(self) -> dict:
        """读 ACB（GET /v1/agents/{id}）。"""
        return self.client.request("GET", f"/v1/agents/{self.id}")

    def task(self) -> Task:
        """调度器分给我的任务：先读 ACB 里的 task_id，再读任务（GET /v1/tasks/{id}）。"""
        t = self.client.request("GET", f"/v1/tasks/{self.acb()['task_id']}")
        return Task(
            id=t["id"],
            prompt=t.get("prompt", ""),
            role=t.get("role", ""),
            deps=t.get("deps") or [],
            ctx_refs=t.get("ctx_refs") or [],
        )

    def context(self) -> Context:
        """自己的上下文视图。"""
        return Context(self)

    def llm(self, ctx: Context, tools: list[str] | None = None) -> Reply:
        """模型调用（POST /v1/agents/{id}/llm）：经模型网关排队，按上下文视图拼 prompt，不直连 API。"""
        r = self.client.request("POST", f"/v1/agents/{self.id}/llm", {"tools": tools or []})
        tc = r.get("tool_call")
        return Reply(
            text=r.get("text", ""),
            tool_call=ToolCall(tc["name"], tc.get("args") or {}) if tc else None,
            usage=r.get("usage") or {},
        )

    def tool(self, name: str, **args) -> dict:
        """工具调用（POST /v1/agents/{id}/tool）：查能力表，进沙箱执行，单独记账；返回结果句柄。"""
        return self.client.request("POST", f"/v1/agents/{self.id}/tool", {"name": name, "args": args})

    def spawn(self, role: str, inherit_ctx: bool = True, deps: list[str] | None = None, **kw) -> Agent:
        """派生子 Agent（POST /v1/agents），上下文按引用继承（写时复制）。"""
        body = {"role": role, "parent": self.id, "inherit_ctx": inherit_ctx, "deps": deps or [], **kw}
        return Agent(self.client, self.client.request("POST", "/v1/agents", body)["id"])

    def wait(self) -> dict:
        """阻塞到这个 Agent 退出，返回退出状态（GET /v1/agents/{id}/wait）。"""
        return self.client.request("GET", f"/v1/agents/{self.id}/wait")

    def exit(self, result: str = "") -> None:
        """结束自己：把结果打到标准输出后退出进程，退出码 0，tianshud 据此把状态转为 EXITED（done）。

        待定：表 2.1 里没有专门的退出接口，结果怎么交给父 Agent 在接口冻结时定。
        """
        print(json.dumps({"result": result}, ensure_ascii=False), flush=True)
        sys.exit(0)


class Runtime:
    """连接到 tianshud 的运行时。"""

    def __init__(self, client: Client):
        self.client = client

    def self(self) -> Agent:
        """自己。Agent 程序由 tianshud 启动，环境变量里有自己的 Agent ID。"""
        if not self.client.agent_id:
            raise RuntimeError("没有设置 TIANSHU_AGENT_ID：Agent 程序应当由 tianshud 启动")
        return Agent(self.client, self.client.agent_id)


def connect(sock: str | None = None, agent_id: str | None = None) -> Runtime:
    """连接 tianshud。默认读环境变量 TIANSHU_SOCK 和 TIANSHU_AGENT_ID。"""
    return Runtime(Client(sock, agent_id))
