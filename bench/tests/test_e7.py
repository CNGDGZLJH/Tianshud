"""E7 测量脚本的测试：baseline 模式自己起服务，能测出延迟；没有 tianshud 时如实报错。"""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import e7_noop  # noqa: E402


def test_baseline(capsys):
    assert e7_noop.main(["--mode", "baseline", "--n", "50", "--warmup", "5"]) == 0
    row = json.loads(capsys.readouterr().out)
    assert row["n"] == 50 and row["mode"] == "baseline"
    assert 0 < row["latency_us_p50"] <= row["latency_us_p95"] <= row["latency_us_p99"]


def test_api_without_daemon(tmp_path, capsys):
    assert e7_noop.main(["--mode", "api", "--sock", str(tmp_path / "none.sock"), "--n", "1"]) == 1
    assert "没有找到" in capsys.readouterr().err
