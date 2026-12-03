"""E8 扩展性：N = 10、50、100、200 时的吞吐，以及 tianshud 的 CPU 和内存占用（表 9.1）。横轴读 n_agents 列。"""

import sys

import plotkit as c

EXP, NAME = "E8", "E8_scale"


def draw(rows):
    fig, (a1, a2, a3) = c.figure(3)
    c.lines(a1, rows, "n_agents", "throughput", "吞吐（任务/分钟）", "Agent 数 N")
    c.lines(a2, rows, "n_agents", "cpu_pct", "tianshud CPU（%）", "Agent 数 N")
    c.lines(a3, rows, "n_agents", "rss_mb", "tianshud 内存（MB）", "Agent 数 N")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
