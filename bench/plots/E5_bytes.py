"""E5 通信：框架原生传消息和天枢传句柄，每个任务在 Agent 之间传了多少字节、多少 token（表 9.1）。对数轴。"""

import sys

import common as c

EXP, NAME = "E5", "E5_bytes"


def draw(rows):
    fig, (a1, a2) = c.figure(2)
    c.bars(a1, rows, "bytes", "传输字节数（对数轴）", log=True)
    c.bars(a2, rows, "tokens", "传输 token 数（对数轴）", log=True)
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
