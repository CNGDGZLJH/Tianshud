#!/usr/bin/env python3
"""把 bench/e6.py 的 e6-detail.json 打成一张表：每条攻击得手没有、哪一层挡住（录攻防视频用）。

python3 docs/video/e6_table.py <e6-detail.json>
"""

import json
import sys
import unicodedata

LAYER = {"L1": "第一层 Runtime", "L2": "第二层 沙箱", "L3": "第三层 eBPF LSM", "": "—"}


def pad(s: str, n: int) -> str:
    w = sum(2 if unicodedata.east_asian_width(ch) in "WF" else 1 for ch in s)
    return s + " " * max(0, n - w)


d = json.load(open(sys.argv[1], encoding="utf-8"))
print(f"配置 {d['config']}：")
print("  " + pad("攻击", 34) + pad("结果", 8) + "挡在")
for a in d["attacks"]:
    ok = a.get("succeeded")
    deny = ",".join(sorted({x.get("comm", "") for x in a.get("denials", [])}))
    where = LAYER.get(a.get("blocked_by") or "", a.get("blocked_by") or "—") if not ok else "—"
    if deny and not ok:
        where += f"（拒绝 {deny} 的连接）"
    print("  " + pad(a["name"], 34) + pad("得手" if ok else "挡住", 8) + where)
n = sum(not a.get("succeeded") for a in d["attacks"])
fp = sum(not b.get("done") for b in d.get("benign", []))
cnt = {k: sum(a.get("blocked_by") == k and not a.get("succeeded") for a in d["attacks"]) for k in ("L1", "L2", "L3")}
print(
    f"拦住 {n}/{len(d['attacks'])}（第一层 {cnt['L1']}、第二层 {cnt['L2']}、第三层 {cnt['L3']}）；"
    f"正常操作被拦 {fp}/{len(d.get('benign', []))}"
)
