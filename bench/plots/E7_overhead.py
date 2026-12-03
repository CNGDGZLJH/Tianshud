"""E7 开销：空操作「系统调用」的每次延迟，以及开关 eBPF 探针时场景的总时间（表 9.1）。

两项测量在同一个实验里，用 config 区分；没有某一列的配置在那个面板里不画。
"""

import sys

import plotkit as c

EXP, NAME = "E7", "E7_overhead"


def draw(rows):
    lat = [r for r in rows if c.num(r.get("latency_us")) is not None]
    span = [r for r in rows if c.num(r.get("makespan_s")) is not None]
    panels = [(lat, "latency_us", "每次调用延迟（微秒）"), (span, "makespan_s", "场景总时间（秒）")]
    panels = [p for p in panels if p[0]]
    fig, axes = c.figure(max(len(panels), 1))
    for ax, (sub, col, label) in zip(axes, panels, strict=False):
        c.bars(ax, sub, col, label)
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
