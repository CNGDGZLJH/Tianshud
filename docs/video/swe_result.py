#!/usr/bin/env python3
"""把 scenarios/swe/run.py 输出的 CSV（带表头）挑几列打成表（录演示视频用）。

python3 docs/video/swe_result.py <a.csv> [<b.csv> ...]
"""

import csv
import sys

COLS = [
    ("task", "任务"),
    ("success", "成功"),
    ("n_agents", "Agent 数"),
    ("makespan_s", "用时 s"),
    ("tokens_prompt", "输入 token"),
    ("tokens_cached", "命中 token"),
    ("tokens_output", "输出 token"),
    ("msg_bytes", "消息字节"),
]
rows = []
for f in sys.argv[1:]:
    with open(f, encoding="utf-8") as fh:
        rows += list(csv.DictReader(fh))
print("  ".join(f"{h:<12}" if i == 0 else f"{h:>8}" for i, (_, h) in enumerate(COLS)))
for r in rows:
    cells = []
    for i, (k, _) in enumerate(COLS):
        v = r.get(k, "")
        if k == "makespan_s" and v:
            v = f"{float(v):.1f}"
        cells.append(f"{v:<14}" if i == 0 else f"{v:>10}")
    print("  ".join(cells))
