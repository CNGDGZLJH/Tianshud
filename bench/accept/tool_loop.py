"""模型驱动的工具调用循环的实机验证：模型回复里要工具 → tianshud 在沙箱里执行 → 结果段进视图 → 再问模型。

两种写法各跑一次：直接用 SDK（me.llm(ctx, tools=...)），以及 LangGraph 适配器的 TianshuChatModel.bind_tools。
默认用模拟服务和剧本 tools/scripts/tool_loop.json（模型依次要 list_dir、read_file、grep，最后给结论）；
--backend vllm 时用 3090 上的真模型（Qwen3-8B，hermes 解析工具调用），看它自己会不会按要求调工具。
判定：三个工具都被模型要过且执行成功，模型最后给出了不调工具的回复，三个工具结果都作为段进了视图。
tianshud 要 root，在 openEuler 虚拟机里跑（先 make build）：
    sudo .venv/bin/python bench/accept/tool_loop.py [--backend vllm] [--out /tmp/tool-loop]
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

import ch6  # noqa: E402
from adapters_tools import CALC, UTIL  # noqa: E402
from ch6 import Daemon, load, wait_for  # noqa: E402

AGENT = HERE / "tool_loop_agent.py"
SCRIPT = ch6.REPO / "tools" / "scripts" / "tool_loop.json"


def judge(r: dict) -> dict:
    ok_tools = {c["tool"] for c in r.get("calls", []) if c.get("ok")}
    tool_segs = [s for s in r.get("view", {}).get("segments", []) if s.get("kind") in ("tool", "toolout")]
    checks = {
        "list_dir": "list_dir" in ok_tools,
        "read_file": "read_file" in ok_tools,
        "grep": "grep" in ok_tools,
        "final_reply": bool(r.get("final")),
        "in_view": len(tool_segs) >= 3,
    }
    return {"pass": all(checks.values()) and "error" not in r, "checks": checks, "steps": len(r.get("calls", []))}


def run(base: Path, mode: str, timeout: float) -> dict:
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
                "id": f"tool-loop-{mode}",
                "role": "planner",
                "prompt": f"工具循环验证：{mode}",
                "est": 10,
                "program": [sys.executable, str(AGENT), mode, str(out)],
                "workdir": str(out),
            },
        )
        wait_for(lambda: bool(list(out.glob("waiting-*"))), 60, "Agent 报到")
        agent = next(out.glob("waiting-*")).name.removeprefix("waiting-")
        d.restart([f"{agent}:repo/{n}={out / 'repo' / n}" for n in ("calc.py", "util.py")])
        (out / "go").touch()
        wait_for(lambda: (out / f"{mode}.json").exists(), timeout, f"{mode} 的结果")
    r = load(out, mode)
    return {**judge(r), "raw": r}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--out", default="/tmp/tool-loop")
    ap.add_argument("--backend", choices=["mock", "vllm"], default="mock")
    ap.add_argument("--vllm-url", default="http://10.0.2.2:18000", help="vLLM 地址，不带 /v1")
    a = ap.parse_args()
    if os.geteuid() != 0:
        print("要 root：sudo .venv/bin/python bench/accept/tool_loop.py", file=sys.stderr)
        return 2
    ch6.BACKEND.update(name=a.backend, url=a.vllm_url.rstrip("/"), mock_args=["--script", str(SCRIPT)])
    base = Path(a.out)
    base.mkdir(parents=True, exist_ok=True)
    timeout = 120 if a.backend == "mock" else 600
    summary = {m: run(base, m, timeout) for m in ("sdk", "langgraph")}
    (base / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=1), encoding="utf-8")
    for m, s in summary.items():
        print(f"{m}：{'PASS' if s['pass'] else 'FAIL'} 步数 {s['steps']} {json.dumps(s['checks'], ensure_ascii=False)}")
    print(f"详细结果：{base / 'summary.json'}")
    return 0 if all(s["pass"] for s in summary.values()) else 1


if __name__ == "__main__":
    sys.exit(main())
