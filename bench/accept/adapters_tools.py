"""框架适配器带工具调用的实机验证：LangGraph 和 AutoGen 的 tianshu_tools() 经真 tianshud 进沙箱。

每种适配器起一套模拟服务和 tianshud（数据目录从空的开始），提交一个 planner 角色的任务跑 adapters_agent.py；
Agent 报到后带着 -tool-input 重启 tianshud，把一个两文件的小仓库分给它，再放行。判定：
    list_dir 列出两个文件；read_file 读回原文；grep 找到 calc.py 里 def add 那一行；
    bash 不在 planner 的能力表里，被拒；三个成功的工具结果都已经作为段映射进 Agent 的视图。
tianshud 要 root，在 openEuler 虚拟机里跑（先 make build）：
    sudo .venv/bin/python bench/accept/adapters_tools.py [--out /tmp/adapters-tools]
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))

from ch6 import Daemon, load, wait_for  # noqa: E402

AGENT = HERE / "adapters_agent.py"
CALC = "def add(a, b):\n    return a + b\n"
UTIL = "def double(x):\n    return add(x, x)\n"


def judge(r: dict) -> dict:
    calls = {c["tool"]: c for c in r.get("calls", [])}
    text = {k: c.get("content", "") for k, c in calls.items()}
    tool_segs = [s for s in r.get("view", {}).get("segments", []) if s.get("kind") in ("tool", "toolout")]
    checks = {
        "list_dir": calls.get("list_dir", {}).get("ok") and all(n in text["list_dir"] for n in ("calc.py", "util.py")),
        "read_file": calls.get("read_file", {}).get("ok") and "return a + b" in text["read_file"],
        "grep": calls.get("grep", {}).get("ok") and "calc.py" in text["grep"] and "def add" in text["grep"],
        "bash_denied": "bash" in calls and not calls["bash"].get("ok"),
        "in_view": len(tool_segs) >= 3,
    }
    return {"pass": all(checks.values()) and "error" not in r, "checks": checks, "tool_segments": len(tool_segs)}


def run(base: Path, mode: str) -> dict:
    out = base / mode
    shutil.rmtree(out, ignore_errors=True)
    (out / "repo").mkdir(parents=True)
    (out / "repo" / "calc.py").write_text(CALC, encoding="utf-8")
    (out / "repo" / "util.py").write_text(UTIL, encoding="utf-8")
    with Daemon(base / f"daemon-{mode}", {"layout": "stable", "swap_out": True, "compress": "off"}) as d:
        d.client.request(
            "POST",
            "/v1/tasks",
            {
                "id": f"adapters-{mode}",
                "role": "planner",
                "prompt": f"适配器工具验证：{mode}",
                "est": 10,
                "program": [sys.executable, str(AGENT), mode, str(out)],
                "workdir": str(out),
            },
        )
        wait_for(lambda: bool(list(out.glob("waiting-*"))), 60, "Agent 报到")
        agent = next(out.glob("waiting-*")).name.removeprefix("waiting-")
        d.restart([f"{agent}:repo/{n}={out / 'repo' / n}" for n in ("calc.py", "util.py")])
        (out / "go").touch()
        wait_for(lambda: (out / f"{mode}.json").exists(), 120, f"{mode} 的结果")
    r = load(out, mode)
    return {**judge(r), "raw": r}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--out", default="/tmp/adapters-tools")
    a = ap.parse_args()
    if os.geteuid() != 0:
        print("要 root：sudo .venv/bin/python bench/accept/adapters_tools.py", file=sys.stderr)
        return 2
    base = Path(a.out)
    base.mkdir(parents=True, exist_ok=True)
    summary = {m: run(base, m) for m in ("langgraph", "autogen")}
    (base / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=1), encoding="utf-8")
    for m, s in summary.items():
        print(f"{m}：{'PASS' if s['pass'] else 'FAIL'} {json.dumps(s['checks'], ensure_ascii=False)}")
    print(f"详细结果：{base / 'summary.json'}")
    return 0 if all(s["pass"] for s in summary.values()) else 1


if __name__ == "__main__":
    sys.exit(main())
