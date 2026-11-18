"""tianshud 的客户端：Unix socket 上的 HTTP 加 JSON。只用标准库。"""

from __future__ import annotations

import http.client
import json
import os
import socket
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
    """底层客户端：一次请求一个连接，简单可靠。"""

    def __init__(self, sock: str | None = None, agent_id: str | None = None, timeout: float = 600):
        self.sock = sock or os.environ.get("TIANSHU_SOCK") or DEFAULT_SOCK
        self.agent_id = agent_id if agent_id is not None else os.environ.get("TIANSHU_AGENT_ID", "")
        self.timeout = timeout

    def request(self, method: str, path: str, body: Any = None) -> Any:
        conn = _UnixHTTPConnection(self.sock, self.timeout)
        try:
            headers = {"Content-Type": "application/json"}
            if self.agent_id:
                headers["X-Agent-Id"] = self.agent_id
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

    def health(self) -> dict:
        return self.request("GET", "/v1/health")


class Agent:
    """一个 Agent 的句柄。方法名照规划书代码 3.2。"""

    def __init__(self, client: Client, agent_id: str):
        self.client, self.id = client, agent_id

    def acb(self) -> dict:
        """读自己的 ACB。"""
        return self.client.request("GET", f"/v1/agents/{self.id}")

    def llm(self, messages: list[dict], tools: list[str] | None = None, **kw) -> dict:
        """模型调用：经模型网关排队，不直连 API。"""
        body = {"messages": messages, "tools": tools or [], **kw}
        return self.client.request("POST", f"/v1/agents/{self.id}/llm", body)

    def tool(self, name: str, **args) -> dict:
        """工具调用：查能力表，进沙箱执行，单独记账。"""
        return self.client.request("POST", f"/v1/agents/{self.id}/tool", {"name": name, "args": args})

    def spawn(self, role: str, program: list[str], inherit_ctx: bool = True, **kw) -> Agent:
        """派生子 Agent，上下文按引用继承（写时复制）。"""
        body = {"role": role, "program": program, "parent": self.id, "inherit_ctx": inherit_ctx, **kw}
        acb = self.client.request("POST", "/v1/agents", body)
        return Agent(self.client, acb["id"])

    def wait(self) -> dict:
        """阻塞到这个 Agent 退出，返回它最后的 ACB。"""
        return self.client.request("GET", f"/v1/agents/{self.id}/wait")

    def signal(self, sig: str) -> dict:
        """suspend、resume、kill。"""
        return self.client.request("POST", f"/v1/agents/{self.id}/signal", {"signal": sig})


class Runtime:
    """连接到 tianshud 的运行时。"""

    def __init__(self, client: Client):
        self.client = client

    def self(self) -> Agent:
        if not self.client.agent_id:
            raise RuntimeError("没有设置 TIANSHU_AGENT_ID：Agent 程序应当由 tianshud 启动")
        return Agent(self.client, self.client.agent_id)

    def agent(self, agent_id: str) -> Agent:
        return Agent(self.client, agent_id)

    def health(self) -> dict:
        return self.client.health()


def connect(sock: str | None = None, agent_id: str | None = None) -> Runtime:
    """连接 tianshud。默认读环境变量 TIANSHU_SOCK 和 TIANSHU_AGENT_ID。"""
    return Runtime(Client(sock, agent_id))
