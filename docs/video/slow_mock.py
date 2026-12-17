#!/usr/bin/env python3
"""录演示视频用：把 tools/mock_llm.py 的模拟延迟放慢若干倍再启动，让 tsctl ps 和面板时间线上的状态变化看得清。

只改这个进程里的两个延迟常数，其余参数原样交给 mock_llm.main()：
    python3 docs/video/slow_mock.py --slow 6 --port 8915 --script tools/scripts/swe_planner.json ...
"""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "tools"))
import mock_llm  # noqa: E402

args = sys.argv[1:]
k = 1.0
if "--slow" in args:
    i = args.index("--slow")
    k = float(args[i + 1])
    del args[i : i + 2]
mock_llm.PREFILL_MS_PER_TOK *= k
mock_llm.DECODE_MS_PER_TOK *= k
sys.argv = [sys.argv[0], *args]
mock_llm.main()
