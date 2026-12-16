"""msgcount.ntok 和模拟服务记 prompt token 的 ntok 一致（E5 两边同一把尺子）。"""

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scenarios"))
sys.path.insert(0, str(ROOT / "tools"))

import mock_llm  # noqa: E402
import msgcount  # noqa: E402


def test_same_as_mock_llm():
    for s in [
        "a",
        "hello world",
        "数据说明：每行一个城市",
        "【任务：data-001】子问题 1\n平均值",
        "x" * 4097,
        "seg-0123abcd",
    ]:
        assert msgcount.ntok(s) == mock_llm.ntok(s)
    assert msgcount.ntok("") == 0


def test_measure():
    assert msgcount.measure("你好", ["seg-1"]) == (len("你好".encode()) + 5, 2 + 1)
