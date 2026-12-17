"""bench/e2_summary.py：正式 E2 的汇总（docs/notes/2026-12-16-E2正式.md）。

读 bench/run.py 的 runs.csv，按场景 × 档算：成功率、每任务 prompt token（均值 ± 标准差、中位数）、
缓存命中、命中率、输出 token、折算费用、运行出错次数；再把天枢各档和 B0 按（任务, 种子）逐对比较。

费用按 DeepSeek 官方价目折算（2026-12-16 查的 deepseek-v4-flash 非思考模式，即原 deepseek-chat）：
输入命中 0.02 元/百万 token，输入未命中 1 元/百万，输出 2 元/百万。真实运行在 3090 的 vLLM 上，不花钱，
这里只是把 token 换算成同一把尺子。命中数取 vLLM V0 引擎在 usage 里回报的 prompt_tokens_details.cached_tokens。

    .venv/bin/python bench/e2_summary.py results/2026-12-16/E2/runs.csv --out docs/notes/w4-data/E2-formal
"""

from __future__ import annotations

import argparse
import csv
import statistics as st
from collections import defaultdict
from pathlib import Path

PRICE = {"hit": 0.02, "miss": 1.0, "out": 2.0}  # 元 / 百万 token
ARMS = ["B0", "share", "stable", "swap", "affinity"]
SCEN = {"swe": "场景一", "data": "场景二"}


def num(r, k):
    try:
        return float(r.get(k) or 0)
    except ValueError:
        return 0.0


def cost(r) -> float:
    p, c, o = num(r, "tokens_prompt"), num(r, "tokens_cached"), num(r, "tokens_output")
    return ((p - c) * PRICE["miss"] + c * PRICE["hit"] + o * PRICE["out"]) / 1e6


def scen(r) -> str:
    return "data" if str(r.get("task", "")).startswith("data-") else "swe"


def msd(xs):
    if not xs:
        return "", "", ""
    return st.mean(xs), (st.pstdev(xs) if len(xs) > 1 else 0.0), st.median(xs)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("runs", nargs="+")
    ap.add_argument("--out", required=True)
    a = ap.parse_args()
    rows = []
    for f in a.runs:
        with open(f, encoding="utf-8") as fh:
            rows += list(csv.DictReader(fh))
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    for r in rows:
        r["cost_cny"] = f"{cost(r):.6f}" if r.get("status") == "ok" else ""
    keys = list(rows[0].keys())
    for r in rows:
        keys += [k for k in r if k not in keys]
    with (out / "runs.csv").open("w", newline="", encoding="utf-8") as fh:
        w = csv.DictWriter(fh, fieldnames=keys)
        w.writeheader()
        w.writerows(rows)

    g = defaultdict(list)
    for r in rows:
        g[(scen(r), r["config"])].append(r)
    summ = []
    for s in ("swe", "data"):
        for arm in ARMS:
            rs = g.get((s, arm), [])
            if not rs:
                continue
            ok = [r for r in rs if r.get("status") == "ok"]
            pt = [num(r, "tokens_prompt") for r in ok]
            ct = [num(r, "tokens_cached") for r in ok]
            m, sd, md = msd(pt)
            summ.append(
                {
                    "scenario": s,
                    "config": arm,
                    "runs": len(rs),
                    "status_error": sum(r.get("status") != "ok" for r in rs),
                    "success": sum(num(r, "success") >= 1 for r in rs),
                    "success_rate": round(sum(num(r, "success") >= 1 for r in rs) / len(rs), 3),
                    "prompt_mean": round(m, 1) if ok else "",
                    "prompt_std": round(sd, 1) if ok else "",
                    "prompt_median": round(md, 1) if ok else "",
                    "cached_mean": round(st.mean(ct), 1) if ok else "",
                    "hit_rate": round(sum(ct) / sum(pt), 4) if sum(pt) else "",
                    "output_mean": round(st.mean(num(r, "tokens_output") for r in ok), 1) if ok else "",
                    "cost_mean_cny": round(st.mean(cost(r) for r in ok), 6) if ok else "",
                    "restarts_total": int(sum(num(r, "restarts") for r in rs)),
                    "makespan_median_s": round(st.median(num(r, "makespan_s") for r in ok), 1) if ok else "",
                }
            )
    with (out / "summary.csv").open("w", newline="", encoding="utf-8") as fh:
        w = csv.DictWriter(fh, fieldnames=list(summ[0]))
        w.writeheader()
        w.writerows(summ)

    # 逐对比较：同一场景、同一（任务, 种子），天枢某档 / B0
    idx = {(r["config"], r["task"], r["seed"]): r for r in rows if r.get("status") == "ok"}
    pairs = []
    for s in ("swe", "data"):
        for arm in ARMS[1:]:
            pr, pc, wins, both_ok, ts_only, b0_only = [], [], 0, 0, 0, 0
            clean = []  # 两边都成功、天枢没有重启：上下文机制的干净对比（失败的任务天枢会被监督者重启，token 成倍）
            for (c, t, sd), r in idx.items():
                if c != arm or scen(r) != s or ("B0", t, sd) not in idx:
                    continue
                b = idx[("B0", t, sd)]
                pr.append(num(r, "tokens_prompt") / max(1.0, num(b, "tokens_prompt")))
                pc.append(cost(r) / max(1e-12, cost(b)))
                wins += num(r, "tokens_prompt") < num(b, "tokens_prompt")
                sa, sb = num(r, "success") >= 1, num(b, "success") >= 1
                both_ok += sa and sb
                if sa and sb and num(r, "restarts") == 0:
                    clean.append(num(r, "tokens_prompt") / max(1.0, num(b, "tokens_prompt")))
                ts_only += sa and not sb
                b0_only += sb and not sa
            if pr:
                pairs.append(
                    {
                        "scenario": s,
                        "config": arm,
                        "pairs": len(pr),
                        "prompt_ratio_median": round(st.median(pr), 3),
                        "prompt_ratio_mean": round(st.mean(pr), 3),
                        "cost_ratio_median": round(st.median(pc), 3),
                        "fewer_prompt_than_b0": wins,
                        "both_success": both_ok,
                        "only_tianshu_success": ts_only,
                        "only_b0_success": b0_only,
                        "clean_pairs": len(clean),
                        "clean_prompt_ratio_median": round(st.median(clean), 3) if clean else "",
                        "clean_prompt_ratio_mean": round(st.mean(clean), 3) if clean else "",
                    }
                )
    if pairs:
        with (out / "paired.csv").open("w", newline="", encoding="utf-8") as fh:
            w = csv.DictWriter(fh, fieldnames=list(pairs[0]))
            w.writeheader()
            w.writerows(pairs)
    for x in summ:
        print(x)
    for x in pairs:
        print(x)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
