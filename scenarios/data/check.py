"""scenarios/data/check.py：场景二的判分。报告里要能找到每一个标准答案数字，才算成功。

标准答案在 task.json 的 expected 里（gen_scripts.py 用参考代码在数据上算出来的）。
数字比较留一点余量：模型可能少写一位小数（3700.7 和 3700.66 都算对，3700 不算），也可能写千分位逗号。

负责人：安南。
"""

from __future__ import annotations

import re

NUM = re.compile(r"-?\d+(?:\.\d+)?")


def numbers(text: str) -> list[float]:
    """取出文本里的全部数字（先去掉数字之间的千分位逗号）。"""
    text = re.sub(r"(?<=\d),(?=\d{3}\b)", "", text)
    return [float(x) for x in NUM.findall(text)]


def close(x: float, v: float) -> bool:
    return abs(x - v) <= 0.051  # 标准答案保留两位小数；少写一位（四舍五入到一位）也算对


def check_report(report: str, expected: list[dict]) -> tuple[bool, list[dict]]:
    """返回 (是否全部找到, 没找到的那些 expected 项)。"""
    found = numbers(report)
    missing = [e for e in expected if not any(close(x, e["value"]) for x in found)]
    return not missing, missing
