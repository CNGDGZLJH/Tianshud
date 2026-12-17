"""E2 正式实验（不走 make_all，自带参数）（12-17，真模型 Qwen3-8B-AWQ）：每个任务平均的 prompt token，两个面板。

左：场景二（数据分析），五档各自的 prompt token，按前缀缓存命中、未命中堆叠，柱顶写成功数/25。
右：场景一（SWE），B0 和天枢四档；天枢拆成首代（第一次重启之前）和重启以后多出的两段
（`bench/e2_restart_split.py` 从 trace.db 和 tianshud.log 拆出），柱顶写重启次数。

用法：python bench/plots/e2_formal.py --runs docs/notes/w4-data/E2.csv \
        --split docs/notes/w4-data/E2-restart-split.csv --out docs/notes/w4-data
"""

import argparse
import csv
import sys
from collections import defaultdict
from pathlib import Path

import plotkit as c

ARMS = ["B0", "share", "stable", "swap", "affinity"]
LABEL = {"B0": "B0", "share": "共享", "stable": "+稳定前缀", "swap": "+换出", "affinity": "+亲和"}


def mean(xs):
    return sum(xs) / len(xs) if xs else 0.0


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--runs", required=True)
    ap.add_argument("--split", required=True)
    ap.add_argument("--out", required=True)
    a = ap.parse_args(argv)
    c.setup()
    runs = [r for r in csv.DictReader(open(a.runs, encoding="utf-8")) if r.get("exp") == "E2"]
    split = list(csv.DictReader(open(a.split, encoding="utf-8")))
    by = defaultdict(list)
    for r in runs:
        by[(r["scenario"], r["config"])].append(r)
    gen1 = defaultdict(list)
    for s in split:
        gen1[s["config"]].append((int(s["prompt_gen1"]), int(s["prompt_after_restart"])))

    fig, (ax1, ax2) = c.figure(2, width=6.8)
    xs = list(range(len(ARMS)))
    # 场景二
    hit = [mean([int(r["tokens_cached"]) for r in by[("data", g)]]) for g in ARMS]
    tot = [mean([int(r["tokens_prompt"]) for r in by[("data", g)]]) for g in ARMS]
    ax1.bar(xs, hit, width=0.6, color=c.MAIN, label="缓存命中")
    ax1.bar(
        xs, [t - h for t, h in zip(tot, hit, strict=True)], width=0.6, bottom=hit, color=c.MAIN_LIGHT, label="未命中"
    )
    for x, g, t in zip(xs, ARMS, tot, strict=True):
        ok = sum(int(r["success"]) for r in by[("data", g)])
        ax1.annotate(f"{ok}/25", (x, t), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=7)
    ax1.set_xticks(xs, [LABEL[g] for g in ARMS], fontsize=7)
    ax1.set_ylabel("每次运行的 prompt token")
    ax1.set_title("场景二（数据分析）", fontsize=8)
    ax1.legend(loc="upper right", fontsize=6)
    # 场景一
    first, extra, rs = [], [], []
    for g in ARMS:
        if g == "B0":
            first.append(mean([int(r["tokens_prompt"]) for r in by[("swe", g)]]))
            extra.append(0.0)
            rs.append(0)
        else:
            sw = [
                s for s in split if s["config"] == g and s["task"].split("-")[0] in ("humanize", "toolz", "inflection")
            ]
            first.append(mean([int(s["prompt_gen1"]) for s in sw]))
            extra.append(mean([int(s["prompt_after_restart"]) for s in sw]))
            rs.append(sum(int(r["restarts"]) for r in by[("swe", g)]))
    ax2.bar(xs, first, width=0.6, color=c.MAIN, label="首代（第一次重启前）")
    ax2.bar(xs, extra, width=0.6, bottom=first, color=c.GRAYS[2], label="重启以后")
    for x, f, e, n in zip(xs, first, extra, rs, strict=True):
        ax2.annotate(f"重启 {n}", (x, f + e), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=7)
    ax2.set_xticks(xs, [LABEL[g] for g in ARMS], fontsize=7)
    ax2.set_title("场景一（SWE，两边成功率都是 0/25）", fontsize=8)
    ax2.legend(loc="upper right", fontsize=6)
    for ax in (ax1, ax2):
        ax.set_ylim(top=ax.get_ylim()[1] * 1.12)  # 给柱顶的字和图例留空
        ax.yaxis.set_major_formatter(c.plt.FuncFormatter(lambda v, _: f"{v / 1000:.0f}K"))
    fig.tight_layout()
    paths = c.save(fig, Path(a.out), "E2_formal")
    print(f"E2_formal：{len(runs)} 行 → {paths[0]}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
