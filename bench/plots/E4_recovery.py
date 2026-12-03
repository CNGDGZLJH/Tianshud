"""E4 容错：故障概率 0、5%、10%、20% 下 B0 和天枢的任务成功率、恢复时间（表 9.1）。横轴读 fault_p 列。"""

import sys

import plotkit as c

EXP, NAME = "E4", "E4_recovery"


def draw(rows):
    fig, (a1, a2) = c.figure(2)
    c.lines(a1, rows, "fault_p", "success", "任务成功率", "注入故障的概率", rate=True)
    a1.set_ylim(0, 1.05)
    c.percent(a1)
    if c.has(rows, "recovery_s"):
        c.lines(a2, rows, "fault_p", "recovery_s", "恢复时间（秒）", "注入故障的概率")
    else:
        c.lines(a2, rows, "fault_p", "blast_radius", "爆炸半径（受影响的 Agent 数）", "注入故障的概率")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
