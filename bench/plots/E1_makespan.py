"""E1 调度：各调度配置的总完成时间和 OOM 次数（表 9.1；场景三，N、内存容量各取几档）。

有 n_agents 列且不止一档时，横轴是 N、每个配置一条线；否则每个配置一根柱子。
"""

import sys

import plotkit as c

EXP, NAME = "E1", "E1_makespan"


def draw(rows):
    fig, (a1, a2) = c.figure(2)
    if len(c.ordered(rows, "n_agents")) > 1:
        c.lines(a1, rows, "n_agents", "makespan_s", "总完成时间（秒）", "Agent 数 N")
        c.lines(a2, rows, "n_agents", "oom", "OOM 次数", "Agent 数 N")
    else:
        c.bars(a1, rows, "makespan_s", "总完成时间（秒）")
        c.bars(a2, rows, "oom", "OOM 次数")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
