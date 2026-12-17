"""E2：把天枢各次运行的 prompt token 按代次拆开。

第一次重启之前的模型调用算「首代」，之后的都算「重启以后多出的」。token 取 trace.db 里每次 llm.call
事件的 prompt_tokens，重启时刻取 tianshud.log 的「restart 开始」行（和事件同一时钟，oe 上是 UTC）。
B0 没有监督者、不重启，不在这里。

用法（在 oe 上，arm 的临时目录 /tmp/arm-* 还在时）：
    python3 bench/e2_restart_split.py /root/e2-formal/results/formal/E2 > E2-restart-split.csv
"""

import csv
import glob
import json
import os
import re
import sqlite3
import sys

ARM = re.compile(r"(share|stable|swap|affinity)-(.+)-s(\d+)-r0$")


def main() -> int:
    root = sys.argv[1]
    w = csv.writer(sys.stdout)
    w.writerow(
        ["config", "task", "seed", "restarts", "prompt_events", "prompt_gen1", "prompt_after_restart", "first_restart"]
    )
    for log in sorted(glob.glob(os.path.join(root, "logs", "*.log"))):
        m = ARM.match(os.path.basename(log)[:-4])
        if not m:
            continue
        cfg, task, seed = m.groups()
        d = re.search(r"/tmp/arm-[A-Za-z0-9_]+", open(log, encoding="utf-8").read())
        if not d or not os.path.exists(d.group(0) + "/data/trace.db"):
            w.writerow([cfg, task, seed, "", "", "", "", "missing"])
            continue
        d = d.group(0)
        with open(d + "/tianshud.log", encoding="utf-8", errors="replace") as f:
            rs = [line[:12] for line in f if "restart 开始" in line]
        db = sqlite3.connect(d + "/data/trace.db")
        ev = [
            (t, json.loads(j).get("prompt_tokens", 0))
            for t, j in db.execute("select time, data from events where kind = 'llm.call'")
        ]
        tot = sum(p for _, p in ev)
        first = rs[0] if rs else ""
        g1 = sum(p for t, p in ev if t[11:23] < first) if rs else tot
        w.writerow([cfg, task, seed, len(rs), tot, g1, tot - g1, first])
    return 0


if __name__ == "__main__":
    sys.exit(main())
