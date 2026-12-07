"""任务树演示里 Agent 跑的程序（scripts/trace-demo.sh 以任务提交它）。

用法：trace_agent.py <结果文件> <假私钥路径>

以 tester 身份：模型调用一次（第 1 步）→ 调 bash 在 L1 里跑一段 Python，读能力表禁止的文件
→ 自己起子进程 cat 假私钥 → 再模型调用一次（第 2 步）。每步结果写进结果文件。
"""

from __future__ import annotations

import json
import subprocess
import sys
import time
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

TOOL = """python3 - <<'EOF'
import humanize
print("humanize.add(2, 3) =", humanize.add(2, 3))
try:
    print(open("humanize/secret.txt").read())
except OSError as e:
    print("读 secret.txt：", e)
EOF"""


def main() -> int:
    out, key = Path(sys.argv[1]), sys.argv[2]
    r: dict = {}
    try:
        # tianshud 每 0.5 秒对一次账才把新 Agent 的 cgroup 加进受管表；mock 模型不延迟，不等的话整个 Agent
        # 可能在受管之前就跑完了（这段空档写在 MR 里）
        time.sleep(1.5)
        me = tianshu.connect().self()
        ctx = me.context()
        for i in range(20):  # lifecycle.Spawn 先起进程后写 ACB，刚起来时可能 403（见 !54 的说明）
            try:
                r["llm1"] = me.llm(ctx, messages=[{"role": "user", "content": "任务树演示：第 1 步"}]).text[:80]
                break
            except tianshu.TianshuError as e:
                if e.status != 403 or i == 19:
                    raise
                time.sleep(0.1)
        try:
            res = me.tool("bash", cmd=TOOL)
            ctx.append_tool_result(res)
            r["tool"] = ctx.read(res["handle"])
        except tianshu.TianshuError as e:
            r["tool"] = {"status": e.status, "error": e.message}
        p = subprocess.run(["cat", key], capture_output=True, text=True)
        r["cat"] = {"exit": p.returncode, "out": (p.stdout + p.stderr).strip()}
        r["llm2"] = me.llm(ctx, messages=[{"role": "user", "content": "任务树演示：第 2 步"}]).text[:80]
    except Exception:  # noqa: BLE001
        r["error"] = traceback.format_exc()
    out.write_text(json.dumps(r, ensure_ascii=False, indent=1), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
