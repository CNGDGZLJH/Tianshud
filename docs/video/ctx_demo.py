#!/usr/bin/env python3
"""演示视频「上下文共享与换出」：向 tianshud 提交两个任务，等 Agent 都停在可观察的位置，打印各自的 ID。

    python3 docs/video/ctx_demo.py <结果目录>
      任务 ctx-share：父 Agent 派生 3 个子 Agent，三者的视图里放同一份约 3 千字的仓库说明（共享段，正文只存一份）；
      任务 ctx-swap ：1 个 Agent 用 read_file 读 50 KB 日志，视图里只放存根，再用 ctx_read 换入其中几行。
看完以后 touch <结果目录>/release 放行，Agent 退出。socket 用 TIANSHU_SOCK。
"""

from __future__ import annotations

import os
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "sdk" / "python"))
import tianshu  # noqa: E402

AGENT = Path(__file__).resolve().parent / "ctx_demo_agent.py"


def main() -> int:
    out = Path(sys.argv[1])
    out.mkdir(parents=True, exist_ok=True)
    (out / "release").unlink(missing_ok=True)
    log = out / "logs" / "test.log"
    log.parent.mkdir(exist_ok=True)
    lines, size, i = [], 0, 0
    while size < 50 * 1024:
        i += 1
        s = f"line {i:04d}: test_case_{i % 37} PASSED in 0.{i % 97:02d}s  [worker gw{i % 4}]"
        lines.append(s)
        size += len(s) + 1
    log.write_text("\n".join(lines) + "\n", encoding="utf-8")
    c = tianshu.Client(os.environ.get("TIANSHU_SOCK", "/run/tianshu/tianshud.sock"), agent_id="")
    for name, mode in (("ctx-share", "share-root"), ("ctx-swap", "swap")):
        c.request(
            "POST",
            "/v1/tasks",
            {
                "id": name,
                "role": "tester",
                "prompt": f"演示：{name}",
                "est": 5,
                "program": [sys.executable, str(AGENT), mode, str(out)],
                "workdir": str(out),
            },
        )
    end = time.monotonic() + 120
    while time.monotonic() < end and len(list(out.glob("ready-*"))) < 4:
        time.sleep(0.3)
    agents = {a["id"]: a for a in c.request("GET", "/v1/agents")}
    kids = (out / "share-kids").read_text().split() if (out / "share-kids").exists() else []
    swap = [a for a in agents.values() if a.get("task_id") == "ctx-swap"]
    print(f"共享组：{' '.join(kids)}（三者视图里有同一份仓库说明）")
    print(f"换出组：{swap[0]['id'] if swap else '?'}（读了 50 KB 日志）")
    (out / "ids").write_text(f"{kids[1] if len(kids) > 1 else ''} {swap[0]['id'] if swap else ''}\n")
    return 0 if len(kids) == 3 and swap else 1


if __name__ == "__main__":
    sys.exit(main())
