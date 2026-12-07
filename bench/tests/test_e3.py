"""bench/e3.py 的测试：不进沙箱的对照一档能出一行完整的 JSON；真起 bwrap 的一档要设 TIANSHU_TEST_BWRAP=1。"""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

BENCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(BENCH))
import e3  # noqa: E402


def run(config):
    out = subprocess.run(
        [sys.executable, str(BENCH / "e3.py"), "--config", config, "--n", "4"],
        capture_output=True,
        text=True,
        check=True,
    )
    row = json.loads(out.stdout)
    assert row["config"] == config and row["status"] == "ok" and row["n"] == 4
    assert row["start_latency_ms"] > 0
    if os.geteuid() == 0:
        assert row["mem_mb"] > 0
    else:
        assert row["mem_mb"] == ""
    return row


def test_host_row():
    run("L0-host")


def test_rss_of_self():
    assert e3.rss_kb(str(os.getpid())) > 0


@pytest.mark.skipif(
    os.environ.get("TIANSHU_TEST_BWRAP") != "1", reason="设 TIANSHU_TEST_BWRAP=1 才起 bubblewrap（#11）"
)
def test_l1_row():
    host, l1 = run("L0-host"), run("L1")
    assert l1["start_latency_ms"] > host["start_latency_ms"]  # 沙箱总比直接执行慢
