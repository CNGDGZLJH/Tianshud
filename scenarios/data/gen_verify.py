"""scenarios/data/gen_verify.py：生成「必须真执行」的验证剧本（issue #7）。

原剧本（tools/scripts/data_*.json）里 Analyst 的结论和 Reporter 的报告都是写死的，Analyst 的 bash
没执行也能判分通过。验证剧本加两道门槛：
  - Analyst：上下文里出现这段脚本在数据上应有的输出行（生成时在宿主上跑一遍得到），才给出正确结论，
    否则回「没有算出结果」；
  - Reporter：上下文里出现这个任务全部 Analyst 的正确结论，才写出带数字的报告。
所以用验证剧本判分通过，就说明数字确实是 Analyst 在沙箱里算出来的。

用法：python3 scenarios/data/gen_verify.py <输出的 analyst 剧本> <输出的 reporter 剧本>
"""

import json
import re
import subprocess
import sys
from pathlib import Path

repo = Path(__file__).resolve().parents[2]
src = json.loads((repo / "tools/scripts/data_analyst.json").read_text(encoding="utf-8"))
rules = []
for r in src["rules"]:
    tid = next(re.search(r"【任务：(.+?)】", w).group(1) for w in r["when"] if "任务" in w)
    k = int(next(re.search(r"【子问题：(\d+)】", w).group(1) for w in r["when"] if "子问题" in w))
    # 门槛：这段脚本在数据上应有的输出行（在宿主上跑一遍得到），只有沙箱里真跑出来才会进上下文
    body = r["replies"][0]["args"]["cmd"].split("\n", 1)[1].rsplit("EOF", 1)[0]
    nums = subprocess.run(
        [sys.executable, "-"],
        input=body,
        capture_output=True,
        text=True,
        check=True,
        cwd=repo / "scenarios/data/datasets",
    ).stdout.splitlines()
    assert nums, (tid, k)
    rules.append({"when": r["when"] + nums, "replies": r["replies"]})
    rules.append({"when": r["when"], "replies": [r["replies"][0], "结论：没有算出结果。"]})
Path(sys.argv[1]).write_text(json.dumps({"role": "analyst", "rules": rules}, ensure_ascii=False), encoding="utf-8")
print(len(rules), "条规则")

# Reporter：上下文里出现这个任务全部 Analyst 的正确结论，才写出带数字的报告。
conclusions = {}
for r in src["rules"]:
    tid = next(re.search(r"【任务：(.+?)】", w).group(1) for w in r["when"] if "任务" in w)
    conclusions.setdefault(tid, []).append(r["replies"][1])
rep = json.loads((repo / "tools/scripts/data_reporter.json").read_text(encoding="utf-8"))
rules = []
for r in rep["rules"]:
    tid = next(re.search(r"【任务：(.+?)】", w).group(1) for w in r["when"] if "任务" in w)
    rules.append({"when": r["when"] + conclusions[tid], "replies": r["replies"]})
    rules.append({"when": r["when"], "replies": ["分析报告：Analyst 没有给出数字。"] * len(r["replies"])})
Path(sys.argv[2]).write_text(json.dumps({"role": "reporter", "rules": rules}, ensure_ascii=False), encoding="utf-8")
print(len(rules), "条 Reporter 规则")
