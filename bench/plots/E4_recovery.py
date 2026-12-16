"""E4 容错：故障概率 0、5%、10%、20% 下三档（天枢、B0、B0+重试）的成功率、恢复时间、爆炸半径（表 9.1）。

上下两行是场景三（合成 DAG，30 个 Agent）和场景一（20 个修 bug 任务一起跑）；没有某个场景的数据就只画一行。
档位从 config 列的前缀读（tianshu-、b0-、b0r-，bench/experiments/E4.yaml 的 grid；fix- 是 A 线
12-16 两处修复（在途消息重投、无进展挂死检测）合进 main 以后重跑的天枢一档，有它时修复前那条画浅色）；12-04 的旧数据
config 只有 p0、p5……，按天枢算。横轴读 fault_prob（旧名 fault_p）。
  成功率：场景三是完成的节点 / 30，场景一是隐藏测试通过的任务 / 20（先按种子算，再对种子求均值和标准差）；
  恢复时间：天枢是 Agent 从 →FAILED 到被重启成 READY；B0+重试是进程退出到重新拉起；B0 不恢复，没有这条线；
  爆炸半径：自己没故障（场景一：任务里没触发故障），却因为别人的故障没完成（没通过）的节点（任务）数，目标 0。
"""

import sys

import plotkit as c

EXP, NAME = "E4", "E4_recovery"
ARMS = [
    ("fix", "天枢（12-16 修复后）", c.MAIN),
    ("tianshu", "天枢", c.MAIN_LIGHT),
    ("b0r", "B0+重试", c.GRAYS[0]),
    ("b0", "B0", c.GRAYS[2]),
]
SCENS = [("synth", "场景三（30 个 Agent）", "节点数（每次运行）"), ("swe", "场景一（20 个任务）", "任务数（每次运行）")]


def arm_of(r):
    cfg = r.get("config", "")
    for key in ("fix", "tianshu", "b0r", "b0"):
        if cfg.startswith(key + "-"):
            return key
    return "tianshu"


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
    if not keep:
        return
    xs, pts = [k[0] for k in keep], [k[1] for k in keep]
    err = c.clip01(pts) if clip else [p[1] for p in pts]
    ax.errorbar(xs, [p[0] for p in pts], yerr=err, color=color, label=label, marker="o", markersize=3.5,
                linewidth=1.4, capsize=3, elinewidth=0.8)  # fmt: skip


def draw(rows):
    import matplotlib.pyplot as plt

    scens = [s for s in SCENS if any((r.get("scenario") or "synth") == s[0] for r in rows)]
    fig, axes = plt.subplots(len(scens), 3, figsize=(9.0, 2.5 * len(scens)), squeeze=False)
    for (scen, title, unit), (a1, a2, a3) in zip(scens, axes, strict=True):
        sub = [r for r in rows if (r.get("scenario") or "synth") == scen]
        succ = "success_rate" if c.has(sub, "success_rate") else "success"
        for key, label, color in ARMS:
            mine = [r for r in sub if arm_of(r) == key]
            if not mine:
                continue
            plot(a1, *series(mine, succ, rate=True), color, label, clip=True)
            if key != "b0":
                plot(a2, *series(mine, "recovery_s_mean"), color, label)
            plot(a3, *series(mine, "blast_radius"), color, label)
        a1.set_ylim(0, 1.05)
        c.percent(a1)
        a1.set_ylabel("成功率")
        a1.set_title(title, fontsize=9, loc="left")
        a2.set_ylim(bottom=0)
        a2.set_ylabel("恢复时间（秒）")
        a3.set_ylim(bottom=-0.3)
        a3.set_ylabel(f"爆炸半径：{unit}")
        a1.legend(fontsize=7)
        for ax in (a1, a2, a3):
            ax.set_xlabel("注入故障的概率")
            ax.set_xticks([0, 0.05, 0.1, 0.2])
            ax.grid(axis="x", visible=False)
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
