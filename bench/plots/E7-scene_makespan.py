"""E7 场景级开销：开关 eBPF 探针时每个任务的总完成时间（表 9.1）。模拟服务不模拟延迟，时间主要是天枢自身和工具进程。"""

import sys

import plotkit as c

EXP, NAME = "E7-scene", "E7-scene_makespan"


def draw(rows):
    fig, axes = c.figure(1)
    c.bars(axes[0], rows, "makespan_s", "每个任务的总完成时间（秒）")
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
