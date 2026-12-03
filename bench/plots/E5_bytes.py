"""E5 通信：框架原生传消息和天枢传句柄，每个任务在 Agent 之间传了多少字节、多少 token（表 9.1）。对数轴。"""

import sys

import plotkit as c

EXP, NAME = "E5", "E5_bytes"


def draw(rows):
    cols = [
        (k, t) for k, t in (("bytes", "传输字节数（对数轴）"), ("tokens", "传输 token 数（对数轴）")) if c.has(rows, k)
    ]
    fig, axes = c.figure(len(cols) or 1)
    for ax, (k, t) in zip(axes, cols, strict=False):
        c.bars(ax, rows, k, t, log=True)  # 某一列还没人填（全空）时只画有的，对数轴画不了全空的列
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
