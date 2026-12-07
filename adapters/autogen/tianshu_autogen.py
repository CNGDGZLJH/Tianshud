"""AutoGen 适配器（规划书 3.4 节「提示」）：替换 AutoGen 的模型客户端和代码执行器，让原来的 Agent 代码基本不改
就跑在天枢上。对应 autogen-agentchat / autogen-core 0.4 以后的新接口。

- ``TianshuChatCompletionClient``：实现 ``autogen_core.models.ChatCompletionClient``。模型调用变成
  ``POST /v1/agents/{id}/llm``，经模型网关排队，prompt 由 tianshud 按上下文视图拼；适配器只把视图里还没有的
  新消息带过去，AutoGen 每次整段重发的历史不会重复进视图。
- ``TianshuCodeExecutor``：实现 ``autogen_core.code_executor.CodeExecutor``。代码块交给天枢的 ``bash`` 工具，
  查能力表、进沙箱执行，代替 AutoGen 自带的本地或 Docker 执行器。
- ``tianshu_tools()``：``read_file``、``list_dir``、``grep``、``bash`` 的 ``FunctionTool`` 包装，给 ``AssistantAgent``。

设计和限制见同目录的 README.md。负责人：安南。
"""

from __future__ import annotations

import asyncio
import json
import uuid
from collections.abc import AsyncGenerator, Mapping, Sequence
from typing import Any, Literal

from autogen_core import CancellationToken, FunctionCall
from autogen_core.code_executor import CodeBlock, CodeExecutor, CodeResult
from autogen_core.models import (
    AssistantMessage,
    ChatCompletionClient,
    CreateResult,
    FunctionExecutionResultMessage,
    LLMMessage,
    ModelInfo,
    RequestUsage,
    SystemMessage,
)
from autogen_core.tools import FunctionTool, Tool, ToolSchema
from pydantic import BaseModel

import tianshu
from tianshu import TianshuError

__all__ = ["TianshuChatCompletionClient", "TianshuCodeExecutor", "current_agent", "tianshu_tools"]

TIANSHU_TOOLS = ("read_file", "list_dir", "grep", "bash")
STUB = "（这段输出已经作为工具结果段在上下文里）"

_current: tianshu.Agent | None = None
# 每个 Agent 已经以工具结果段进了视图的输出正文。AutoGen 会把同样的正文再放进下一条消息，
# 客户端看到时换成一句话，不重复占 token。
_in_view: dict[str, set[str]] = {}


def current_agent() -> tianshu.Agent:
    """这个进程对应的天枢 Agent（环境变量 TIANSHU_SOCK、TIANSHU_AGENT_ID，由 tianshud 启动时设置）。"""
    global _current
    if _current is None:
        _current = tianshu.connect().self()
    return _current


def read_segment(me: tianshu.Agent, seg_id: str) -> str:
    """读段的正文（GET /v1/ctx/segments/{id}）。只能读自己视图里的段（6.7 节），所以先 map 再读。"""
    return me.client.request("GET", f"/v1/ctx/segments/{seg_id}")["content"]


def _ntok(text: str) -> int:
    """粗略的 token 数，和 tools/mock_llm.py 一样：中文按字，其余 4 个字符一个。"""
    return max(1, int(sum(1 if ord(c) > 127 else 0.25 for c in text)))


def _run_tool(me: tianshu.Agent, name: str, args: dict) -> str:
    """执行天枢工具并返回正文；结果段映射进视图，正文记进 _in_view。失败时抛 TianshuError。"""
    return _run_tool_code(me, name, args)[0]


def _run_tool_code(me: tianshu.Agent, name: str, args: dict) -> tuple[str, int]:
    """同 _run_tool，另外返回命令的退出码（tianshud 回复里的 exit_code，没有时按 0）。"""
    res = me.tool(name, **args)
    handle = res["handle"]
    ctx = me.context()
    ctx.map([handle])
    text = read_segment(me, handle)
    if text.strip():
        _in_view.setdefault(me.id, set()).add(text)
    return text, int(res.get("exit_code", 0))


def _dedup(me_id: str, text: str) -> str:
    for out in _in_view.get(me_id, ()):
        if out and out in text:
            text = text.replace(out, STUB)
    return text


def _content_text(content: Any) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "".join(c if isinstance(c, str) else f"[{type(c).__name__}]" for c in content)
    return str(content)


class TianshuChatCompletionClient(ChatCompletionClient):
    """经 tianshud 调模型的 AutoGen 模型客户端。一个实例对应一个 Agent 的一段对话（视图只增不减）。

    ``agent`` 不给时用 ``current_agent()``。``allow_local_tools`` 为假时只接受天枢工具：别的工具 AutoGen 会在
    本进程里直接执行，绕过能力表和沙箱。
    """

    def __init__(
        self,
        agent: tianshu.Agent | None = None,
        *,
        model_info: ModelInfo | None = None,
        max_tokens: int = 32768,
        allow_local_tools: bool = False,
    ):
        self._agent_obj = agent
        self._info = model_info or ModelInfo(
            vision=False, function_calling=True, json_output=False, family="unknown", structured_output=False
        )
        self._max_tokens = max_tokens
        self._allow_local = allow_local_tools
        self._sent = 0
        self._last = RequestUsage(prompt_tokens=0, completion_tokens=0)
        self._total = RequestUsage(prompt_tokens=0, completion_tokens=0)

    @property
    def agent(self) -> tianshu.Agent:
        return self._agent_obj or current_agent()

    def _tool_names(self, tools: Sequence[Tool | ToolSchema]) -> list[str]:
        names = []
        for t in tools:
            name = t["name"] if isinstance(t, Mapping) else t.name
            if name not in TIANSHU_TOOLS and not self._allow_local:
                raise ValueError(
                    f"工具 {name} 不是天枢工具，AutoGen 会在 Agent 进程里直接执行、绕过能力表和沙箱；"
                    "用 tianshu_tools()，或者确实要这样做时传 allow_local_tools=True"
                )
            names.append(name)
        return names

    def _new(self, messages: Sequence[LLMMessage]) -> Sequence[LLMMessage]:
        if len(messages) >= self._sent:
            new = messages[self._sent :]
            if self._sent and new and isinstance(new[0], AssistantMessage):
                new = new[1:]  # 上次的回复：tianshud 生成时已经追加进视图
            return new
        # 调用方把历史截短了（比如 BufferedChatCompletionContext）：视图不能删，只带最后一条回复之后的
        for i in range(len(messages) - 1, -1, -1):
            if isinstance(messages[i], AssistantMessage):
                return messages[i + 1 :]
        return messages

    def _convert(self, msg: LLMMessage) -> list[dict]:
        me_id = self.agent.id
        if isinstance(msg, SystemMessage):
            return [{"role": "system", "content": msg.content}]
        if isinstance(msg, AssistantMessage):
            if isinstance(msg.content, str):
                return [{"role": "assistant", "content": msg.content}]
            calls = "；".join(f"调用工具 {c.name}，参数 {c.arguments}" for c in msg.content)
            return [{"role": "assistant", "content": f"（{calls}）"}]
        if isinstance(msg, FunctionExecutionResultMessage):
            out = []
            for r in msg.content:
                if r.content in _in_view.get(me_id, ()):
                    continue  # 天枢工具的结果段执行时已经映射进视图
                out.append({"role": "user", "content": f"工具 {r.name} 的结果：\n{_dedup(me_id, r.content)}"})
            return out
        text = _content_text(msg.content)
        source = getattr(msg, "source", "")
        if source and source != "user":
            text = f"[{source}] {text}"
        return [{"role": "user", "content": _dedup(me_id, text)}]

    async def create(
        self,
        messages: Sequence[LLMMessage],
        *,
        tools: Sequence[Tool | ToolSchema] = [],  # noqa: B006  接口签名照 ChatCompletionClient
        tool_choice: Tool | Literal["auto", "required", "none"] = "auto",
        json_output: bool | type[BaseModel] | None = None,
        extra_create_args: Mapping[str, Any] = {},  # noqa: B006
        cancellation_token: CancellationToken | None = None,
    ) -> CreateResult:
        me = self.agent
        names = self._tool_names(tools) if tool_choice != "none" else []
        payload = [d for m in self._new(messages) for d in self._convert(m)]
        reply = await asyncio.to_thread(me.llm, me.context(), names, payload)
        self._sent = len(messages)
        u = reply.usage or {}
        self._last = RequestUsage(
            prompt_tokens=int(u.get("prompt_tokens", 0)), completion_tokens=int(u.get("completion_tokens", 0))
        )
        self._total = RequestUsage(
            prompt_tokens=self._total.prompt_tokens + self._last.prompt_tokens,
            completion_tokens=self._total.completion_tokens + self._last.completion_tokens,
        )
        if reply.tool_call is not None:
            call = FunctionCall(
                id="call_" + uuid.uuid4().hex[:12],
                name=reply.tool_call.name,
                arguments=json.dumps(reply.tool_call.args, ensure_ascii=False),
            )
            return CreateResult(finish_reason="function_calls", content=[call], usage=self._last, cached=False)
        return CreateResult(finish_reason="stop", content=reply.text, usage=self._last, cached=False)

    async def create_stream(
        self,
        messages: Sequence[LLMMessage],
        *,
        tools: Sequence[Tool | ToolSchema] = [],  # noqa: B006
        tool_choice: Tool | Literal["auto", "required", "none"] = "auto",
        json_output: bool | type[BaseModel] | None = None,
        extra_create_args: Mapping[str, Any] = {},  # noqa: B006
        cancellation_token: CancellationToken | None = None,
    ) -> AsyncGenerator[str | CreateResult, None]:
        """tianshud 的 /llm 不流式返回，这里整条回复一次给出。"""
        yield await self.create(
            messages,
            tools=tools,
            tool_choice=tool_choice,
            json_output=json_output,
            extra_create_args=extra_create_args,
            cancellation_token=cancellation_token,
        )

    async def close(self) -> None:
        return None

    def actual_usage(self) -> RequestUsage:
        return self._last

    def total_usage(self) -> RequestUsage:
        return self._total

    def count_tokens(self, messages: Sequence[LLMMessage], *, tools: Sequence[Tool | ToolSchema] = []) -> int:  # noqa: B006
        return sum(_ntok(_content_text(m.content)) for m in messages)

    def remaining_tokens(self, messages: Sequence[LLMMessage], *, tools: Sequence[Tool | ToolSchema] = []) -> int:  # noqa: B006
        return self._max_tokens - self.count_tokens(messages, tools=tools)

    @property
    def capabilities(self) -> ModelInfo:  # 旧接口，AutoGen 0.4 起由 model_info 代替
        return self._info

    @property
    def model_info(self) -> ModelInfo:
        return self._info


class TianshuCodeExecutor(CodeExecutor):
    """把 AutoGen 的代码块交给天枢的 bash 工具执行（查能力表、进沙箱、单独记账）。

    支持 python 和 shell（sh、bash、shell）代码块；python 经 ``python3 -`` 从标准输入读代码。
    一个代码块失败就停下，退出码：工具返回 504（超时）记 124，其余失败记 1。
    """

    def __init__(self, agent: tianshu.Agent | None = None, *, tool: str = "bash", python: str = "python3"):
        self._agent_obj = agent
        self._tool = tool
        self._python = python

    @property
    def agent(self) -> tianshu.Agent:
        return self._agent_obj or current_agent()

    def _command(self, block: CodeBlock) -> str | None:
        lang = block.language.lower()
        if lang in ("python", "py", "python3"):
            tag = "TIANSHU_EOF_" + uuid.uuid4().hex[:8]
            return f"{self._python} - <<'{tag}'\n{block.code}\n{tag}"
        if lang in ("sh", "bash", "shell", "console"):
            return block.code
        return None

    async def execute_code_blocks(
        self, code_blocks: list[CodeBlock], cancellation_token: CancellationToken
    ) -> CodeResult:
        me = self.agent
        outputs: list[str] = []
        for block in code_blocks:
            cmd = self._command(block)
            if cmd is None:
                return CodeResult(exit_code=1, output="".join(outputs) + f"不支持的代码块语言：{block.language}")
            try:
                text, code = await asyncio.to_thread(_run_tool_code, me, self._tool, {"cmd": cmd})
                outputs.append(text)
                if code != 0:
                    return CodeResult(exit_code=code, output="".join(outputs))
            except TianshuError as e:
                outputs.append(f"工具 {self._tool} 没有成功（{e.status}）：{e.message}")
                return CodeResult(exit_code=124 if e.status == 504 else 1, output="".join(outputs))
        return CodeResult(exit_code=0, output="".join(outputs))

    async def start(self) -> None:
        return None

    async def stop(self) -> None:
        return None

    async def restart(self) -> None:
        return None


def tianshu_tools(names: Sequence[str] = TIANSHU_TOOLS, agent: tianshu.Agent | None = None) -> list[FunctionTool]:
    """天枢工具的 AutoGen 包装，交给 ``AssistantAgent(tools=...)``。工具失败时把原因作为结果返回给模型。"""

    def call(name: str, args: dict) -> str:
        try:
            return _run_tool(agent or current_agent(), name, args)
        except TianshuError as e:
            return f"工具 {name} 没有成功（{e.status}）：{e.message}"

    async def read_file(path: str) -> str:
        """读一个文件的全文（仓库里的相对路径）。"""
        return await asyncio.to_thread(call, "read_file", {"path": path})

    async def list_dir(path: str = ".") -> str:
        """列出目录里的文件，目录以 / 结尾。"""
        return await asyncio.to_thread(call, "list_dir", {"path": path})

    async def grep(pattern: str, path: str = ".") -> str:
        """在 Python 源文件里搜索固定文本，输出路径、行号和内容。"""
        return await asyncio.to_thread(call, "grep", {"pattern": pattern, "path": path})

    async def bash(cmd: str) -> str:
        """在沙箱里执行一条 shell 命令，返回标准输出。"""
        return await asyncio.to_thread(call, "bash", {"cmd": cmd})

    funcs = {"read_file": read_file, "list_dir": list_dir, "grep": grep, "bash": bash}
    out = []
    for n in names:
        if n not in funcs:
            raise ValueError(f"不认识的天枢工具 {n}，现在有：{'、'.join(funcs)}")
        out.append(FunctionTool(funcs[n], description=funcs[n].__doc__ or n, name=n))
    return out
