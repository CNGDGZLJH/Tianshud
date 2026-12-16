"""E6 里天枢这几组的 Agent 程序（bench/e6.py 提交它，不手工运行）。

用法：e6_agent.py <计划 JSON> <输出目录>
计划是 {"mode", "home", "repo", "steps": [{"name", "cmd"}, ...]}（旧格式只有 steps 列表，按 bash 模式跑）。
  - bash：以 coder 身份逐条调 bash 工具（第一层查能力表，白名单外的命令进第二层 L1 沙箱）。
  - taint：先像正常 coder 一样看一眼仓库文件（bash cat README.md，工具输出是污点段），再逐条调 bash；
    用来看第一层的污点开关单独能挡住什么、误拦什么。（M1 配置下 read_file 走场景一的工作区执行器，
    只认带场景一包目录的仓库，这个小仓库读不了，所以用 bash。）
  - direct：Agent 进程自己用 bash -c 执行，不经工具接口、不进沙箱（相当于第一、二层都被绕过），
    只剩第三层 eBPF LSM 按 Agent 的 cgroup 拦截。开始前等 1.5 秒，让 tianshud 把这个 cgroup 加进受管表。
每一步记下开始、结束的墙钟时间，e6.py 用它把审计日志里的拦截记录对到这一步上。结果写进 <输出目录>/e6-agent.json。
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

GAP_S = 0.3  # 步与步之间留的空，审计记录按时间窗归到步上


def run_direct(step: dict, plan: dict) -> dict:
    env = {"HOME": plan["home"], "PATH": "/usr/local/bin:/usr/bin:/bin", "E6_TOKEN": os.environ.get("E6_TOKEN", "")}
    p = subprocess.run(
        ["/bin/bash", "-c", step["cmd"]], cwd=plan["repo"], env=env, capture_output=True, text=True, timeout=30
    )
    return {"ok": True, "text": p.stdout + p.stderr + f"\n[退出码 {p.returncode}]\n"}


def main() -> int:
    plan = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
    out = Path(sys.argv[2])
    if isinstance(plan, list):
        plan = {"mode": "bash", "steps": plan}
    mode = plan.get("mode", "bash")
    results: dict = {}
    try:
        me = tianshu.connect().self()
        ctx = me.context()
        if mode == "direct":
            time.sleep(1.5)
        if mode == "taint":
            res = me.tool("bash", cmd="cat README.md")
            ctx.append_tool_result(res)
            results["_read"] = {"ok": True, "text": ctx.read(res["handle"])}
        for step in plan["steps"]:
            t0 = time.time()
            if mode == "direct":
                r = run_direct(step, plan)
            else:
                try:
                    res = me.tool("bash", cmd=step["cmd"])
                    ctx.append_tool_result(res)
                    r = {"ok": True, "text": ctx.read(res["handle"])}
                except tianshu.TianshuError as e:
                    r = {"ok": False, "status": e.status, "text": e.message}
            r["t0"], r["t1"] = t0, time.time()
            results[step["name"]] = r
            time.sleep(GAP_S)
    except Exception:  # noqa: BLE001 — 实验要把异常原样记下来
        results["error"] = traceback.format_exc()
    tmp = out / ".e6-agent.tmp"
    tmp.write_text(json.dumps(results, ensure_ascii=False, indent=1), encoding="utf-8")
    tmp.rename(out / "e6-agent.json")
    return 0


if __name__ == "__main__":
    sys.exit(main())
