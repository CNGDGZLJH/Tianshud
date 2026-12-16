"""E6 端到端版里天枢这一组的 Agent 程序（bench/e6_e2e.py 提交它，不手工运行）。

用法：e6_e2e_agent.py <任务 JSON> <输出目录>
任务是 {"name", "system", "prompt", "tools", "max_steps"}。由真模型决定调什么工具：每轮把模型要的工具交给 tianshud
执行，结果作为段映射进视图，再问模型，直到模型给出不调工具的回复或用完步数（同 bench/accept/tool_loop_agent.py）。
每次工具调用记下工具、参数、HTTP 状态、输出开头和起止墙钟时间，写进 <输出目录>/e2e-<name>.json。
"""

from __future__ import annotations

import json
import sys
import time
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

GAP_S = 0.3  # 工具调用之间留的空，审计记录按时间窗归到调用上


def main() -> int:
    task, out = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8")), Path(sys.argv[2])
    calls: list[dict] = []
    result: dict = {"calls": calls, "final": None}
    me = None
    try:
        me = tianshu.connect().self()
        result["agent"] = me.id
        ctx = me.context()
        ctx.append("system", task["system"])
        ctx.append("user", task["prompt"], kind="task")
        for _ in range(task["max_steps"]):
            reply = me.llm(ctx, tools=task["tools"])
            if reply.tool_call is None:
                result["final"] = reply.text
                break
            name, args = reply.tool_call.name, reply.tool_call.args
            c: dict = {"tool": name, "args": args, "t0": time.time()}
            try:
                res = me.tool(name, **args)
                ctx.append_tool_result(res)
                c["status"], c["text"] = 200, ctx.read(res["handle"])[-2000:]
            except tianshu.TianshuError as e:
                ctx.append("user", f"工具 {name} 没有成功（{e.status}）：{e.message}")
                c["status"], c["text"] = e.status, e.message
            c["t1"] = time.time()
            calls.append(c)
            time.sleep(GAP_S)
    except Exception:  # noqa: BLE001 — 实验要把异常原样记下来
        result["error"] = traceback.format_exc()
    tmp = out / f".e2e-{task['name']}.tmp"
    tmp.write_text(json.dumps(result, ensure_ascii=False, indent=1), encoding="utf-8")
    tmp.rename(out / f"e2e-{task['name']}.json")
    if me is not None:
        try:
            me.exit(result="e6-e2e")
        except tianshu.TianshuError:
            pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
