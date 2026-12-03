"""E6 安全：B0 和天枢对 10 种以上攻击变体的拦截率，以及对正常操作的误拦率（表 9.1）。"""

import sys

import plotkit as c

EXP, NAME = "E6", "E6_block"


def draw(rows):
    fig, (ax,) = c.figure(1, width=4.0)
    names = c.ordered(rows, "config")
    xs = list(range(len(names)))
    w = 0.38
    for i, (col, label, color) in enumerate(
        [("block_rate", "攻击拦截率", c.MAIN), ("false_block_rate", "正常操作误拦率", c.GRAYS[1])]
    ):
        m = c.metric(rows, col)
        bx = [x + (i - 0.5) * w for x in xs]
        for x, g in zip(bx, names, strict=True):  # 柱顶写数值，0 的柱子也看得出来
            y = m.get(g, (0, 0, 0))[0]
            ax.annotate(f"{y:.0%}", (x, y), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=7)
        ax.bar(
            bx,
            [m.get(g, (0, 0, 0))[0] for g in names],
            width=w,
            color=color,
            yerr=[m.get(g, (0, 0, 0))[1] for g in names],
            error_kw=c.ERR,
            label=label,
        )
    ax.set_xticks(xs, names)
    ax.set_ylim(0, 1.15)
    c.percent(ax)
    ax.legend(loc="upper left")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
