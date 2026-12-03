"""E2 上下文：每个任务平均消耗的 prompt token，按前缀缓存命中和未命中分两段堆叠（表 9.1，9.7 节的出图要求）。

横轴是五种配置（B0、只开共享、加稳定前缀、加换出压缩、加缓存亲和），误差线是总 prompt token 的标准差；
柱顶写缓存命中率。
"""

import sys

import plotkit as c

EXP, NAME = "E2", "E2_tokens"


def draw(rows):
    fig, (ax,) = c.figure(1, width=4.2)
    total = c.metric(rows, "tokens_prompt")
    cached = c.metric(rows, "tokens_cached")
    names = list(total)
    xs = list(range(len(names)))
    hit = [cached.get(g, (0, 0, 0))[0] if c.has(rows, "tokens_cached") else 0 for g in names]
    miss = [total[g][0] - h for g, h in zip(names, hit, strict=True)]
    ax.bar(xs, hit, width=0.6, color=c.MAIN, label="缓存命中")
    ax.bar(
        xs,
        miss,
        width=0.6,
        bottom=hit,
        color=c.MAIN_LIGHT,
        label="未命中",
        yerr=[total[g][1] for g in names],
        error_kw=c.ERR,
    )
    for x, g, h in zip(xs, names, hit, strict=True):
        t = total[g][0]
        if t:
            ax.annotate(
                f"{h / t:.0%}", (x, t + total[g][1]), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=7
            )
    ax.set_xticks(xs, names)
    ax.set_ylabel("每个任务的 prompt token")
    ax.legend(loc="upper center", bbox_to_anchor=(0.5, -0.12), ncol=2)  # 放图下面，不压柱顶的命中率
    fig.tight_layout()
    return fig


if __name__ == "__main__":
    sys.exit(c.main(EXP, NAME, draw))
