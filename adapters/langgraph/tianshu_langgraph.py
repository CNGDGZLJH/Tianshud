"""LangGraph 适配器（规划书 3.4 节「提示」）：让 LangGraph 写的图跑在天枢上。

三样东西，可以单独用：

- ``TianshuChatModel``：LangChain 的聊天模型。模型调用变成 ``POST /v1/agents/{id}/llm``，经模型网关排队，
  prompt 由 tianshud 按这个 Agent 的上下文视图拼；适配器只把视图里还没有的新消息带过去。
- ``tianshu_tools()``：``read_file``、``list_dir``、``grep``、``bash`` 四个工具，
  执行变成 ``POST /v1/agents/{id}/tool``，查能力表、进沙箱；
  结果段的句柄放在 ToolMessage 的 artifact 里，正文不重复进视图。
- ``agent_node``：把一个节点函数包成一个天枢 Agent。图跑到这个节点时，派生一个子 Agent，在它自己的进程
  （cgroup、沙箱、上下文视图、监督）里执行节点函数；状态经黑板传进传出。

设计和限制见同目录的 README.md。负责人：安南。
"""

from __future__ import annotations

import functools
import inspect
import json
import os
import sys
import time
import traceback
import uuid
import warnings
from collections.abc import Callable, Sequence
from typing import Any

from langchain_core._api import LangChainBetaWarning
from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.load import dumpd, load
from langchain_core.messages import AIMessage, BaseMessage, SystemMessage, ToolMessage
from langchain_core.outputs import ChatGeneration, ChatResult
from langchain_core.tools import BaseTool, StructuredTool
from pydantic import BaseModel, Field, PrivateAttr

import tianshu
from tianshu import TianshuError

__all__ = ["AgentNodeError", "TianshuChatModel", "agent_node", "current_agent", "tianshu_tools"]

RUNNER = os.path.join(os.path.dirname(os.path.abspath(__file__)), "_node_runner.py")
MARK = "tianshu_agent"  # AIMessage.additional_kwargs 里记是哪个 Agent 生成的：它的回复 tianshud 已经存进视图

_current: tianshu.Agent | None = None


def current_agent() -> tianshu.Agent:
    """这个进程对应的天枢 Agent（环境变量 TIANSHU_SOCK、TIANSHU_AGENT_ID，由 tianshud 启动时设置）。"""
    global _current
    if _current is None:
        _current = tianshu.connect().self()
    return _current


def read_segment(me: tianshu.Agent, seg_id: str) -> str:
    """读段的正文（GET /v1/ctx/segments/{id}）。只能读自己视图里的段（6.7 节），所以先 map 再读。"""
    return me.client.request("GET", f"/v1/ctx/segments/{seg_id}")["content"]


def _text(msg: BaseMessage) -> str:
    if isinstance(msg.content, str):
        return msg.content
    parts = []
    for block in msg.content:
        if isinstance(block, str):
            parts.append(block)
        elif isinstance(block, dict) and block.get("type") == "text":
            parts.append(str(block.get("text", "")))
    return "".join(parts)


def _convert(msg: BaseMessage, me: tianshu.Agent, ctx: tianshu.Context) -> dict | None:
    """一条 LangChain 消息 → 要追加进视图的 {"role", "content"}；已经在视图里的返回 None。"""
    if isinstance(msg, SystemMessage):
        return {"role": "system", "content": _text(msg)}
    if isinstance(msg, AIMessage):
        if msg.additional_kwargs.get(MARK) == me.id:
            return None  # 我自己的回复，tianshud 生成时已经追加进视图
        text = _text(msg)
        for tc in msg.tool_calls:
            text += f"\n（调用工具 {tc['name']}，参数 {json.dumps(tc['args'], ensure_ascii=False)}）"
        return {"role": "assistant", "content": text}
    if isinstance(msg, ToolMessage):
        art = msg.artifact if isinstance(msg.artifact, dict) else {}
        handle = art.get("handle")
        if handle and art.get("agent") == me.id:
            return None  # 工具结果段执行时已经映射进我的视图
        if handle:
            try:
                ctx.map([handle])  # 别的 Agent 的工具结果：按句柄映射，正文不复制（7.2 节）
                return None
            except TianshuError:
                pass  # 没有授权就退回到复制正文
        return {"role": "user", "content": "工具结果：\n" + _text(msg)}
    return {"role": "user", "content": _text(msg)}


def _tool_names(tools: Sequence[Any], allow_local: bool) -> list[str]:
    names = []
    for t in tools:
        if isinstance(t, str):
            names.append(t)
        elif isinstance(t, BaseTool):
            if not (t.metadata or {}).get("tianshu") and not allow_local:
                raise ValueError(
                    f"工具 {t.name} 不是天枢工具，会在 Agent 进程里直接执行、绕过能力表和沙箱；"
                    "用 tianshu_tools()，或者确实要这样做时传 allow_local_tools=True"
                )
            names.append(t.name)
        elif isinstance(t, dict):
            names.append(t.get("name") or t["function"]["name"])
        else:
            if not allow_local:
                raise ValueError(f"工具 {t!r} 不是天枢工具；确实要在进程里执行时传 allow_local_tools=True")
            names.append(getattr(t, "__name__", str(t)))
    return names


class TianshuChatModel(BaseChatModel):
    """经 tianshud 调模型的聊天模型。一个实例对应一个 Agent 的一段对话（视图只增不减）。

    ``agent`` 不给时用 ``current_agent()``，所以可以在模块顶层建好，在每个节点的子进程里各自用。
    """

    agent: Any = None
    tools: list[str] = Field(default_factory=list)
    allow_local_tools: bool = False
    _sent: int = PrivateAttr(default=0)

    @property
    def _llm_type(self) -> str:
        return "tianshu"

    def _agent(self) -> tianshu.Agent:
        return self.agent or current_agent()

    def bind_tools(self, tools: Sequence[Any], **kwargs: Any):
        return self.bind(tools=_tool_names(tools, self.allow_local_tools), **kwargs)

    def _new(self, messages: list[BaseMessage], me: tianshu.Agent) -> list[BaseMessage]:
        if len(messages) >= self._sent:
            return messages[self._sent :]
        # 调用方把历史截短了：视图不能删，只带最后一条我的回复之后的消息
        for i in range(len(messages) - 1, -1, -1):
            m = messages[i]
            if isinstance(m, AIMessage) and m.additional_kwargs.get(MARK) == me.id:
                return messages[i + 1 :]
        return messages

    def _generate(
        self,
        messages: list[BaseMessage],
        stop: list[str] | None = None,
        run_manager: Any = None,
        **kwargs: Any,
    ) -> ChatResult:
        me = self._agent()
        ctx = me.context()
        payload = [m for m in (_convert(x, me, ctx) for x in self._new(messages, me)) if m]
        reply = me.llm(ctx, tools=kwargs.get("tools", self.tools), messages=payload)
        self._sent = len(messages)
        tool_calls = []
        if reply.tool_call is not None:
            tool_calls.append(
                {
                    "name": reply.tool_call.name,
                    "args": reply.tool_call.args,
                    "id": "call_" + uuid.uuid4().hex[:12],
                    "type": "tool_call",
                }
            )
        u = reply.usage or {}
        inp, out = int(u.get("prompt_tokens", 0)), int(u.get("completion_tokens", 0))
        ai = AIMessage(
            content=reply.text,
            tool_calls=tool_calls,
            additional_kwargs={MARK: me.id},
            usage_metadata={"input_tokens": inp, "output_tokens": out, "total_tokens": inp + out},
        )
        return ChatResult(generations=[ChatGeneration(message=ai)])


# ---- 工具 ----


class _ReadFile(BaseModel):
    path: str = Field(description="仓库里的相对路径")


class _ListDir(BaseModel):
    path: str = Field(default=".", description="仓库里的相对目录")


class _Grep(BaseModel):
    pattern: str = Field(description="要找的固定文本")
    path: str = Field(default=".", description="在哪个目录里找")


class _Bash(BaseModel):
    cmd: str = Field(description="要执行的 shell 命令")


TOOL_SPECS: dict[str, tuple[type[BaseModel], str]] = {
    "read_file": (_ReadFile, "读一个文件的全文"),
    "list_dir": (_ListDir, "列出目录里的文件，目录以 / 结尾"),
    "grep": (_Grep, "在 Python 源文件里搜索固定文本，输出路径、行号和内容"),
    "bash": (_Bash, "在沙箱里执行一条 shell 命令，返回标准输出"),
}


def run_tool(me: tianshu.Agent, name: str, args: dict) -> tuple[str, dict]:
    """执行天枢工具，返回 (正文, artifact)。成功时结果段已映射进视图；失败时 artifact 里没有句柄。"""
    try:
        res = me.tool(name, **args)
    except TianshuError as e:
        return f"工具 {name} 没有成功（{e.status}）：{e.message}", {"error": e.status}
    handle = res["handle"]
    ctx = me.context()
    ctx.map([handle])
    return read_segment(me, handle), {"handle": handle, "agent": me.id}


def tianshu_tools(names: Sequence[str] = tuple(TOOL_SPECS), agent: tianshu.Agent | None = None) -> list[BaseTool]:
    """天枢工具的 LangChain 包装，可以直接交给 ``bind_tools`` 和 ``langgraph.prebuilt.ToolNode``。"""
    tools: list[BaseTool] = []
    for name in names:
        if name not in TOOL_SPECS:
            raise ValueError(f"不认识的天枢工具 {name}，现在有：{'、'.join(TOOL_SPECS)}")
        schema, desc = TOOL_SPECS[name]

        def run(_name: str = name, **args: Any) -> tuple[str, dict]:
            return run_tool(agent or current_agent(), _name, args)

        tools.append(
            StructuredTool.from_function(
                func=run,
                name=name,
                description=desc,
                args_schema=schema,
                response_format="content_and_artifact",
                metadata={"tianshu": True},
            )
        )
    return tools


# ---- 节点包成 Agent ----


class AgentNodeError(RuntimeError):
    """节点在子 Agent 里出错，或者子 Agent 没交回结果就退出了。"""


def _load(obj: Any) -> Any:
    """从黑板还原状态。黑板别的 Agent 也能写，所以只允许还原消息对象。"""
    with warnings.catch_warnings():
        warnings.simplefilter("ignore", LangChainBetaWarning)
        return load(obj, allowed_objects="messages")


def _locate(fn: Callable) -> tuple[str, str]:
    path = inspect.getsourcefile(fn)
    if not path or "<" in fn.__qualname__:
        raise ValueError(f"{fn!r} 要是模块顶层的函数，子 Agent 才能按文件和名字重新找到它")
    return os.path.abspath(path), fn.__qualname__


def _wait(child: tianshu.Agent, timeout_s: float) -> dict:
    deadline = time.monotonic() + timeout_s
    while True:
        left = deadline - time.monotonic()
        if left <= 0:
            raise AgentNodeError(f"子 Agent {child.id} 超过 {timeout_s:g} 秒没有退出")
        try:
            return child.wait(timeout_s=min(left, 30))
        except TianshuError as e:
            if e.status != 408:
                raise


def agent_node(
    fn: Callable | None = None,
    *,
    role: str | None = None,
    timeout_s: float = 600,
    **spawn_kw: Any,
):
    """装饰器：被装饰的节点函数在一个新派生的天枢 Agent 里执行。

    ``role`` 是子 Agent 的角色（决定能力表，默认用函数名）；``spawn_kw`` 原样交给 ``POST /v1/agents``，
    比如 ``quota``、``sandbox_level``、``policy``。节点函数要定义在模块顶层；如果写在直接运行的脚本里，
    脚本的入口要放在 ``if __name__ == "__main__":`` 下面，子 Agent 加载这个文件时不会再跑一遍图。
    """

    def wrap(f: Callable) -> Callable:
        path, qualname = _locate(f)
        name = role or f.__name__

        @functools.wraps(f)
        def node(state: Any) -> Any:
            me = current_agent()
            key = f"lg.{me.id}.{f.__name__}.{uuid.uuid4().hex[:10]}"
            me.board(key + ".in").cas(0, dumpd(state))
            argv = [sys.executable, RUNNER, os.pathsep.join(p for p in sys.path if p), path, qualname, key]
            child = me.spawn(role=name, inherit_ctx=True, program=argv, **spawn_kw)
            status = _wait(child, timeout_s)
            try:
                out, _ = me.board(key + ".out").get()
            except TianshuError as e:
                detail = json.dumps(status, ensure_ascii=False)
                raise AgentNodeError(f"节点 {f.__name__} 的子 Agent {child.id} 没交回结果就退出了：{detail}") from e
            if "error" in out:
                raise AgentNodeError(f"节点 {f.__name__} 在子 Agent {child.id} 里出错：\n{out['error']}")
            return _load(out["update"])

        node.__tianshu_node__ = f  # 子 Agent 里按这个找回原函数
        return node

    return wrap(fn) if fn is not None else wrap


def child_main(path: str, qualname: str, key: str) -> None:
    """子 Agent 进程的入口（_node_runner.py 调用）：取状态、执行节点函数、把结果写回黑板。"""
    import importlib.util

    me = current_agent()
    try:
        spec = importlib.util.spec_from_file_location("__tianshu_node__", path)
        mod = importlib.util.module_from_spec(spec)
        sys.modules["__tianshu_node__"] = mod
        spec.loader.exec_module(mod)
        obj: Any = mod
        for part in qualname.split("."):
            obj = getattr(obj, part)
        fn = getattr(obj, "__tianshu_node__", obj)
        state, _ = me.board(key + ".in").get()
        update = fn(_load(state))
        result = {"update": dumpd(update)}
    except Exception:  # 节点里的任何异常都交回父 Agent，由它在图里抛出
        result = {"error": traceback.format_exc()}
    me.board(key + ".out").cas(0, result)
