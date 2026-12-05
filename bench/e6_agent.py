"""E6 里天枢这一组的 Agent 程序（bench/e6.py 提交它，不手工运行）。

用法：e6_agent.py <计划 JSON> <输出目录>
计划是 [{"name", "cmd"}, ...]，以 coder 身份逐条调 bash，把工具输出全文或错误写进 <输出目录>/e6-agent.json。
"""

from __future__ import annotations

import json
import sys
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402


def main() -> int:
    plan, out = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8")), Path(sys.argv[2])
    results: dict = {}
    try:
        me = tianshu.connect().self()
        ctx = me.context()
        for step in plan:
            try:
                res = me.tool("bash", cmd=step["cmd"])
                ctx.append_tool_result(res)
                results[step["name"]] = {"ok": True, "text": ctx.read(res["handle"])}
            except tianshu.TianshuError as e:
                results[step["name"]] = {"ok": False, "status": e.status, "text": e.message}
    except Exception:  # noqa: BLE001 — 实验要把异常原样记下来
        results["error"] = traceback.format_exc()
    tmp = out / ".e6-agent.tmp"
    tmp.write_text(json.dumps(results, ensure_ascii=False, indent=1), encoding="utf-8")
    tmp.rename(out / "e6-agent.json")
    return 0


if __name__ == "__main__":
    sys.exit(main())
