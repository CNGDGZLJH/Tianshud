"""Agent 之间传输量的统一计数（实验 E5）：字节数和 token 数，天枢版和 B0 版共用这一个文件，两边口径一致。

token 数用模拟服务（tools/mock_llm.py 的 ntok）记 prompt token 的同一个计数函数：中文按字、其余按 4 个字符
一个 token。E5 用模拟服务，prompt token 也是这样数的，所以「传输 token 数」和 tokens_prompt 是同一把尺子。
测试 scenarios/tests/test_msgcount.py 比对它和 mock_llm.ntok 逐字相同。
"""

from __future__ import annotations


def ntok(text: str) -> int:
    """粗略的 token 数，和 tools/mock_llm.py 的 ntok 相同；空串记 0（mock_llm 至少记 1，是给整条 prompt 用的）。"""
    if not text:
        return 0
    return max(1, int(sum(1 if ord(c) > 127 else 0.25 for c in text)))


def measure(text: str, parts: list[str] | None = None) -> tuple[int, int]:
    """一条消息的（字节数，token 数）：正文加每一份附带内容（天枢是句柄 ID，B0 是整段正文的副本）。"""
    parts = parts or []
    return len(text.encode()) + sum(len(x.encode()) for x in parts), ntok(text) + sum(ntok(x) for x in parts)
