"""E2 上下文：每个任务的平均费用和任务成功率（表 9.1）。成功率的误差线是各种子之间的标准差。"""

import sys

import plotkit as c

EXP, NAME = "E2", "E2_cost"


def draw(rows):
    fig, (a1, a2) = c.figure(2)
    c.bars(a1, rows, "cost_cny", "每个任务的费用（元）", fmt="{:.4f}")
    names = c.ordered(rows, "config")
    pts = [c.rate_by_seed([r for r in rows if r.get("config") == g]) for g in names]
    xs = list(range(len(names)))
    a2.bar(
        xs,
        [p[0] for p in pts],
        yerr=c.clip01(pts),
        width=0.6,
        color=c.colors(len(names)),
        error_kw=c.ERR,
    )
    a2.set_xticks(xs, names)
    a2.set_ylim(0, 1.05)
    a2.set_ylabel("任务成功率")
    c.percent(a2)
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
