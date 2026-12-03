"""E3 沙箱：L1、L3 冷启动、L3 快照恢复、Docker 冷启动的启动延迟和内存占用（表 9.1）。延迟差几个数量级，用对数轴。"""

import sys

import plotkit as c

EXP, NAME = "E3", "E3_startup"


def draw(rows):
    fig, (a1, a2) = c.figure(2)
    c.bars(a1, rows, "start_latency_ms", "启动延迟（毫秒，对数轴）", log=True)
    c.bars(a2, rows, "mem_mb", "内存占用（MB）")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
