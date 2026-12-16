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
import re
import sys
from dataclasses import dataclass, field
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scenarios/，msgcount 在这里

from msgcount import measure  # noqa: E402

_SWE_AGENTS = str(Path(__file__).resolve().parents[1] / "swe" / "agents")
if _SWE_AGENTS not in sys.path:
    sys.path.insert(0, _SWE_AGENTS)

import faults  # noqa: E402  scenarios/swe/agents/faults.py：实验 E4 的故障注入，和天枢版同一个钩子

from .hosttools import ToolError, run_tool  # noqa: E402
from .llm import LLM  # noqa: E402

# 护栏（12.11，天枢版和 B0 一字不差，tests 里核对）：模型把上一次失败的工具调用原样再发一次时不执行，
# 改为提示它换写法。真模型下常见 f-string 里写了真换行、同一条报错重发十几次，一次失控就让 E2 的
# token 翻几倍、掩盖机制本身的差别（docs/notes/2026-12-11-E2-token差.md）。8B 模型在 temperature 0 下常常
# 不理提示、照样重发，所以连续拦下 MAX_REPEATS 次就按步数用完结束这次思考。
MAX_REPEATS = 2
REPEAT_HINT = (
    "你这次的工具调用和上一次完全相同，上一次已经失败，这次没有执行。请先看上面的报错，换一种写法再调用"
    "（例如命令里 Python 字符串中的换行要写成 \\n 转义，不要直接换行）。"
)
_NONZERO = re.compile(r"\n\[退出码 -?\d+\]\n$")  # hosttools 给非零退出加的尾巴


class StepLimitError(RuntimeError):
    """think() 的步数用完。"""


@dataclass
class Mail:
    """Agent 之间传的一条消息。attach 是附带内容的完整副本（天枢这里只放段句柄）。"""

    to: str
    text: str
    attach: list[dict] = field(default_factory=list)

    def nbytes(self) -> int:
        return measure(self.text, [m["content"] for m in self.attach])[0]

    def ntokens(self) -> int:
        """和天枢版同一个计数函数（scenarios/msgcount.py），实验 E5 的 msg_tokens。"""
        return measure(self.text, [m["content"] for m in self.attach])[1]


class Agent:
    def __init__(
        self, agent_id: str, role: str, prompt: str, llm: LLM, workdir: str | Path, tools: list[str], task: str = ""
    ):
        self.id = agent_id
        self.task = task  # 任务 ID，只给故障注入用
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
        failed_call, repeats = None, 0  # 上一次失败的 (工具名, 参数)；原样再发不执行（REPEAT_HINT，和天枢版一样）
        for _ in range(max_steps):
            faults.before_llm(self.role, self.task)  # 实验 E4（没有故障计划时什么都不做）
            reply = self.llm.chat(self.id, self.messages, tools)
            self.add("assistant", reply.history)
            if reply.tool_call is None:
                return reply.text, results
            name, args = reply.tool_call["name"], reply.tool_call["args"]
            if failed_call == (name, args):
                repeats += 1
                if repeats >= MAX_REPEATS:
                    raise StepLimitError(f"{self.id} 连续 {repeats + 1} 次发出同一条失败的工具调用")
                self.add("user", REPEAT_HINT)
                continue
            repeats = 0
            try:
                msg = self.tool(name, **args)
                results.append(msg)
                failed_call = (name, args) if _NONZERO.search(msg["content"]) else None
            except ToolError as e:
                self.add("user", f"工具 {name} 没有成功（{e.status}）：{e.message}")
                failed_call = (name, args)
        raise StepLimitError(f"{self.id} 连续调用模型 {max_steps} 次仍没有结束")
