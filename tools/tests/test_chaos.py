import json
import os
import subprocess
import sys
from pathlib import Path

import pytest


@pytest.mark.skipif(sys.platform != "linux" or os.geteuid() != 0, reason="需要 root 创建临时 cgroup")
@pytest.mark.parametrize(("mode", "delta"), [("kill", 0), ("oom", 1)])
def test_isolated_fault(mode, delta):
    tool = Path(__file__).resolve().parents[1] / "chaos.py"
    result = subprocess.run([sys.executable, str(tool), mode], check=True, capture_output=True, text=True, timeout=20)
    assert json.loads(result.stdout) == {"returncode": -9, "oom_kill_delta": delta}
