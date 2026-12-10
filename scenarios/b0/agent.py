"""B0 里的一个 Agent：自己保存整段对话历史，调用模型和工具的循环与天枢版的 think() 一样。

和天枢的区别（这正是对照实验要量的东西）：
  - 历史是这个 Agent 私有的一份消息列表，别人发来的内容整段复制进来（框架默认做法），
    天枢只传段句柄、正文存一份；
  - 消息按到达顺序排列，没有稳定前缀排序，也没有换出和压缩；
  - 工具结果整段放进历史（天枢的大结果只留存根）。

消息格式照天枢拼 prompt 的结果：工具结果作为用户消息「工具结果：\\n…」，
模型的回复（包括工具调用）作为 assistant 消息，工具失败写成「工具 X 没有成功（状态码）：原因」。

负责人：安南。
"""

from __future__ import annotations

import copy
from dataclasses import dataclass, field
from pathlib import Path

from .hosttools import ToolError, run_tool
from .llm import LLM


class StepLimitError(RuntimeError):
    """think() 的步数用完。"""


@dataclass
class Mail:
    """Agent 之间传的一条消息。attach 是附带内容的完整副本（天枢这里只放段句柄）。"""

    to: str
    text: str
    attach: list[dict] = field(default_factory=list)

    def nbytes(self) -> int:
        return len(self.text.encode()) + sum(len(m["content"].encode()) for m in self.attach)


class Agent:
    def __init__(self, agent_id: str, role: str, prompt: str, llm: LLM, workdir: str | Path, tools: list[str]):
        self.id = agent_id
        self.role = role
        self.llm = llm
        self.workdir = workdir
        self.tools = tools
        self.messages: list[dict] = [{"role": "system", "content": prompt}]

    def add(self, role: str, content: str) -> dict:
        m = {"role": role, "content": content}
        self.messages.append(m)
        return m

    def receive(self, mail: Mail) -> None:
        """收信：正文作为用户消息，附件逐条复制进自己的历史。"""
        self.add("user", mail.text)
        self.messages.extend(copy.deepcopy(mail.attach))

    def tool(self, name: str, **args) -> dict:
        """直接执行一个工具（不经过模型），结果追加进历史，返回这条消息。失败时抛 ToolError。"""
        out = run_tool(self.workdir, name, args, self.tools)
        return self.add("user", "工具结果：\n" + out)

    def think(self, tools: list[str], max_steps: int) -> tuple[str, list[dict]]:
        """反复调用模型，模型要工具就执行，直到给出不调工具的回复。

        返回 (最后的回复, 这次思考里得到的工具结果消息)。
        """
        results: list[dict] = []
        for _ in range(max_steps):
            reply = self.llm.chat(self.id, self.messages, tools)
            self.add("assistant", reply.history)
            if reply.tool_call is None:
                return reply.text, results
            name, args = reply.tool_call["name"], reply.tool_call["args"]
            try:
                results.append(self.tool(name, **args))
            except ToolError as e:
                self.add("user", f"工具 {name} 没有成功（{e.status}）：{e.message}")
        raise StepLimitError(f"{self.id} 连续调用模型 {max_steps} 次仍没有结束")
