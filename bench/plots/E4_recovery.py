"""E4 容错：故障概率 0、5%、10%、20% 下的任务成功率、恢复时间、受影响的节点数（表 9.1）。

横轴读 fault_prob 列（bench/e4.py 输出；旧的 fault_p 也认）。grid 里每档故障概率是一个配置（p0、p5……），
画图时按故障概率归成一条线。B0 对比还没做（场景三没有 B0 版本），现在只有天枢。
第三张图两条线：爆炸半径（依赖都完成、自己没故障却没完成，目标 0）和上游故障而受阻的节点数。
"""

import sys

import plotkit as c

EXP, NAME = "E4", "E4_recovery"


def _x(r):
    return c.num(r.get("fault_prob") or r.get("fault_p"))


def series(rows, col, rate=False):
    xs = sorted({_x(r) for r in rows if _x(r) is not None})
    pts = []
    for x in xs:
        sub = [r for r in rows if _x(r) == x]
        pts.append(c.rate_by_seed(sub, col) if rate else c.stat(c.num(r.get(col)) for r in sub))
    return xs, pts


def plot(ax, xs, pts, color, label=None, clip=False):
    keep = [(x, p) for x, p in zip(xs, pts, strict=True) if p[2]]
    xs, pts = [k[0] for k in keep], [k[1] for k in keep]
    err = c.clip01(pts) if clip else [p[1] for p in pts]
    ax.errorbar(xs, [p[0] for p in pts], yerr=err, color=color, label=label, marker="o", markersize=3.5,
                linewidth=1.4, capsize=3, elinewidth=0.8)  # fmt: skip


def draw(rows):
    fig, (a1, a2, a3) = c.figure(3)
    succ = "success_rate" if c.has(rows, "success_rate") else "success"
    plot(a1, *series(rows, succ, rate=True), c.MAIN, clip=True)
    a1.set_ylim(0, 1.05)
    c.percent(a1)
    a1.set_ylabel("任务成功率")
    plot(a2, *series(rows, "recovery_s_mean"), c.MAIN)
    a2.set_ylim(bottom=0)
    a2.set_ylabel("恢复时间（秒）")
    if c.has(rows, "blocked"):
        plot(a3, *series(rows, "blocked"), c.GRAYS[0], "上游故障而受阻")
    plot(a3, *series(rows, "blast_radius"), c.MAIN, "爆炸半径")
    a3.set_ylim(bottom=-0.3)
    a3.set_ylabel("节点数（每次运行，共 30）")
    a3.legend()
    for ax in (a1, a2, a3):
        ax.set_xlabel("注入故障的概率")
        ax.set_xticks([0, 0.05, 0.1, 0.2])
        ax.grid(axis="x", visible=False)
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
