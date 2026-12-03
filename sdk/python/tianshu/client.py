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

通信原语照第 7 章表 7.1（信箱 send/recv，发布订阅 publish/subscribe，黑板 get/cas）：

    me.send(child.id, "补丁已写好，请跑全部测试", refs=["seg:9f2c41"])
    msg = me.recv(timeout_s=30)   # 阻塞；超时返回 None
    board = me.board("swe-team")
    value, version = board.get()
    board.cas(version, {"coder": "a-2"})

每个方法对应表 2.1 的哪个接口写在方法的说明里。请求体和响应体的字段在接口冻结时定稿，
这里先按规划书正文的描述来写，定稿后照 docs/api.md 改。
"""

from __future__ import annotations

import http.client
import json
import os
import socket
import sys
import urllib.parse
from dataclasses import dataclass, field
from typing import Any

DEFAULT_SOCK = "/run/tianshu/tianshud.sock"


class TianshuError(Exception):
    """tianshud 返回了错误。"""

    def __init__(self, status: int, message: str, path: str = ""):
        super().__init__(f"{status} {message} ({path})" if path else f"{status} {message}")
        self.status, self.message, self.path = status, message, path
        self.version: int | None = None  # 黑板 cas 冲突（409）时是黑板上的当前版本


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
            err = cls(resp.status, msg, f"{method} {path}")
            if isinstance(payload, dict) and "version" in payload:
                err.version = int(payload["version"])  # 黑板 cas 冲突时带回当前版本
            raise err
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


@dataclass
class Message:
    """总线上的一条消息（7.1 节的消息格式）。正文只放一句话，大的内容放在段里，refs 只带段 ID。"""

    id: str = ""
    from_: str = ""  # JSON 里叫 from（Python 关键字，这里加下划线）
    to: str = ""
    topic: str = ""
    kind: str = "request"  # request、reply、notify、timeout
    text: str = ""
    refs: list[str] = field(default_factory=list)
    reply_to: str = ""
    deadline_ms: int = 0

    @classmethod
    def from_json(cls, d: dict) -> Message:
        return cls(
            id=d.get("id") or "",
            from_=d.get("from") or "",
            to=d.get("to") or "",
            topic=d.get("topic") or "",
            kind=d.get("kind") or "",
            text=d.get("text") or "",
            refs=list(d.get("refs") or []),
            reply_to=d.get("reply_to") or "",
            deadline_ms=int(d.get("deadline_ms") or 0),
        )

    def to_json(self) -> dict:
        return {
            "id": self.id,
            "from": self.from_,
            "to": self.to,
            "topic": self.topic,
            "kind": self.kind,
            "text": self.text,
            "refs": self.refs,
            "reply_to": self.reply_to,
            "deadline_ms": self.deadline_ms,
        }


class BoardConflictError(TianshuError):
    """黑板 cas 时版本号不匹配（HTTP 409）；version 是黑板上的当前版本。"""

    def __init__(self, version: int, path: str = ""):
        super().__init__(409, "版本号不匹配", path)
        self.version = version


class Board:
    """黑板上的一个键（7.1 节：共享内存加锁）。读出值和版本号，按版本号 cas 写入。"""

    def __init__(self, client: Client, key: str):
        self.client, self.key = client, key
        self._path = "/v1/board/" + urllib.parse.quote(key, safe="")

    def get(self) -> tuple[Any, int]:
        """读黑板（GET /v1/board/{key}），返回 (值, 版本号)；键不存在时返回 (None, 0)。"""
        try:
            e = self.client.request("GET", self._path)
        except TianshuError as err:
            if err.status == 404:
                return None, 0
            raise
        return e.get("value"), int(e.get("version") or 0)

    def cas(self, version: int, value: Any) -> int:
        """版本号等于 version 时写入（PUT /v1/board/{key}），返回新版本号；不匹配抛 BoardConflictError。"""
        try:
            r = self.client.request("PUT", self._path, {"version": version, "value": value})
        except TianshuError as err:
            if err.status == 409:
                raise BoardConflictError(err.version if err.version is not None else -1, err.path) from err
            raise
        return int(r["version"])


class Context:
    """Agent 的上下文视图（第 6 章）。追加内容时先新建段，再映射进视图，正文只存一份。"""

    def __init__(self, agent: Agent):
        self.agent = agent

    def append(self, role: str, content: str, kind: str | None = None) -> str:
        """新建一个段（POST /v1/ctx/segments）并映射进自己的视图（POST /v1/agents/{id}/ctx），返回段 ID。

        kind 是段的类型（system、shared、task、history、tool、summary，见 docs/api.md），不给时由 tianshud
        按 role 定（system 角色是 system，其余是 history）。要通过 refs 发给别人的段用 task：
        history 是私有段，7.2 节规定默认不允许分享。
        """
        body = {"role": role, "content": content}
        if kind:
            body["kind"] = kind
        seg = self.agent.client.request("POST", "/v1/ctx/segments", body)
        self.map([seg["id"]])
        return seg["id"]

    def append_tool_result(self, res: dict) -> None:
        """把工具结果映射进视图。大结果在 tianshud 那边已经存成段，这里只传句柄（6.5 节）。"""
        self.map([res["handle"]])

    def map(self, refs: list[str]) -> None:
        """把别人发来的段句柄映射进自己的视图（POST /v1/agents/{id}/ctx）。

        system、shared、task 段在视图里已经有了就不重复映射；历史和工具结果照样追加。
        """
        self.agent.client.request("POST", f"/v1/agents/{self.agent.id}/ctx", {"op": "map", "refs": refs})

    def unmap(self, refs: list[str]) -> None:
        """把段从自己的视图里去掉（op=unmap）；段没人引用以后由 tianshud 回收。"""
        self.agent.client.request("POST", f"/v1/agents/{self.agent.id}/ctx", {"op": "unmap", "refs": refs})

    def set_budget(self, budget: int) -> dict:
        """设视图的 token 预算（0 表示不限），超了 tianshud 马上按算法 6.1 压缩；返回压缩后的版本、预算和 token 数。"""
        return self.agent.client.request("POST", f"/v1/agents/{self.agent.id}/ctx", {"op": "budget", "budget": budget})

    def compress(self) -> dict:
        """视图超预算时按算法 6.1 压缩（换出、丢弃思考，配置允许时再摘要，最后重置）；没超什么也不做。"""
        return self.agent.client.request("POST", f"/v1/agents/{self.agent.id}/ctx", {"op": "compress"})

    def view(self) -> dict:
        """查看自己的视图（GET /v1/agents/{id}/ctx）：版本、预算、token 数，段按拼 prompt 的顺序带引用计数。"""
        return self.agent.client.request("GET", f"/v1/agents/{self.agent.id}/ctx")

    def read(self, seg_id: str, start: int = 1, end: int = 0) -> str:
        """换入（6.5 节）：调内置工具 ctx_read 读段的第 start 到 end 行（end 为 0 读到尾，一次最多约 1500 token）。

        读到的结果映射进视图，返回文本。seg_id 一般是存根里写的完整段 ID。
        """
        res = self.agent.tool("ctx_read", id=seg_id, start=start, end=end)
        self.map([res["handle"]])
        return self.agent.client.request("GET", f"/v1/ctx/segments/{res['handle']}")["content"]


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

    def llm(self, ctx: Context, tools: list[str] | None = None, messages: list[dict] | None = None) -> Reply:
        """模型调用（POST /v1/agents/{id}/llm）：经模型网关排队，按上下文视图拼 prompt，不直连 API。

        messages 是这次新增的消息（[{"role", "content"}]），tianshud 先把它们存成历史段追加进视图再拼 prompt，
        和先 ctx.append 再调用等价，只是少几次往返。框架适配器（adapters/）用它。
        """
        body: dict[str, Any] = {"tools": tools or []}
        if messages:
            body["messages"] = messages
        r = self.client.request("POST", f"/v1/agents/{self.id}/llm", body)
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

    def wait(self, timeout_s: float | None = None) -> dict:
        """阻塞到这个 Agent 退出，返回退出状态（GET /v1/agents/{id}/wait）。

        timeout_s 不给时用 tianshud 的默认值（30 秒）；到时还没退出，tianshud 返回 408，这里原样抛出。
        """
        q = "" if timeout_s is None else "?" + urllib.parse.urlencode({"timeout_s": f"{timeout_s:g}"})
        return self.client.request("GET", f"/v1/agents/{self.id}/wait{q}")

    def send(
        self,
        to: str,
        text: str,
        refs: list[str] | None = None,
        kind: str = "request",
        reply_to: str = "",
        deadline_ms: int = 0,
    ) -> Message:
        """点对点发消息（POST /v1/bus/send）。对方信箱满时 tianshud 返回 429（背压，7.3 节），这里原样抛出。"""
        m = Message(
            from_=self.id,
            to=to,
            kind=kind,
            text=text,
            refs=list(refs or []),
            reply_to=reply_to,
            deadline_ms=deadline_ms,
        )
        return Message.from_json(self.client.request("POST", "/v1/bus/send", m.to_json()) or m.to_json())

    def publish(self, topic: str, text: str, refs: list[str] | None = None, kind: str = "notify") -> Message:
        """发布到主题（POST /v1/bus/publish），每个订阅者的信箱投递一份。"""
        m = Message(from_=self.id, topic=topic, kind=kind, text=text, refs=list(refs or []))
        return Message.from_json(self.client.request("POST", "/v1/bus/publish", m.to_json()) or m.to_json())

    def subscribe(self, topic: str) -> None:
        """订阅主题（POST /v1/bus/subscribe，表 2.1 之外刘金河加的接口）。"""
        self.client.request("POST", "/v1/bus/subscribe", {"agent": self.id, "topic": topic})

    def recv(self, timeout_s: float = 30) -> Message | None:
        """收一条消息（GET /v1/bus/recv，长轮询）。阻塞期间 tianshud 把我置为 WAITING；超时返回 None。"""
        q = urllib.parse.urlencode({"agent": self.id, "timeout_s": f"{timeout_s:g}"})
        try:
            return Message.from_json(self.client.request("GET", f"/v1/bus/recv?{q}"))
        except TianshuError as err:
            if err.status == 408:
                return None
            raise

    def board(self, key: str) -> Board:
        """黑板上的一个键（GET、PUT /v1/board/{key}）。"""
        return Board(self.client, key)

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
