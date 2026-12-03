"""适配器带工具调用的实机验证里每个 Agent 跑的程序（adapters_tools.py 提交它）。

用法：adapters_agent.py <langgraph|autogen> <输出目录>

先报到、等 runner 带着 -tool-input 重启 tianshud 后放行（同 ch6_agent.py 的 wait_go），
然后经适配器的 tianshu_tools() 依次调 list_dir、read_file、grep，再调一次能力表不允许的 bash，
把每次的结果和调用后视图里的工具结果段写进 <输出目录>/<模式>.json。
"""

from __future__ import annotations

import asyncio
import json
import sys
import traceback
from pathlib import Path

HERE = Path(__file__).resolve()
REPO = HERE.parents[2]
for p in ("sdk/python", "adapters/langgraph", "adapters/autogen", "bench/accept"):
    sys.path.insert(0, str(REPO / p))

from ch6_agent import wait_go  # noqa: E402

import tianshu  # noqa: E402

CALLS = [
    ("list_dir", {"path": "repo"}),
    ("read_file", {"path": "repo/calc.py"}),
    ("grep", {"pattern": "def add", "path": "repo"}),
    ("bash", {"cmd": "true"}),  # planner 的能力表不允许，应当被拒
]


def via_langgraph() -> list[dict]:
    import tianshu_langgraph as tl

    tools = {t.name: t for t in tl.tianshu_tools(["list_dir", "read_file", "grep", "bash"])}
    out = []
    for name, args in CALLS:
        try:
            msg = tools[name].invoke({"type": "tool_call", "id": f"call-{name}", "name": name, "args": args})
            art = msg.artifact or {}
            out.append({"tool": name, "ok": "error" not in art, "content": str(msg.content), "artifact": art})
        except Exception as e:  # noqa: BLE001  记下被拒的原因
            out.append({"tool": name, "ok": False, "error": f"{type(e).__name__}: {e}"})
    return out


def via_autogen() -> list[dict]:
    import tianshu_autogen as ta
    from autogen_core import CancellationToken

    tools = {t.name: t for t in ta.tianshu_tools(["list_dir", "read_file", "grep", "bash"])}

    async def run() -> list[dict]:
        out = []
        for name, args in CALLS:
            res = await tools[name].run_json(args, CancellationToken())
            text = tools[name].return_value_as_string(res)
            out.append({"tool": name, "ok": "没有成功" not in text, "content": text})
        return out

    return asyncio.run(run())


def main() -> int:
    mode, out = sys.argv[1], Path(sys.argv[2])
    me = tianshu.connect().self()
    try:
        wait_go(me, out)
        calls = via_langgraph() if mode == "langgraph" else via_autogen()
        view = me.context().view()
        result = {"agent": me.id, "calls": calls, "view": view}
    except Exception:  # noqa: BLE001
        result = {"agent": me.id, "error": traceback.format_exc()}
    (out / f"{mode}.json").write_text(json.dumps(result, ensure_ascii=False, indent=1), encoding="utf-8")
    me.exit(result="adapters-tools")
    return 0


if __name__ == "__main__":
    sys.exit(main())
