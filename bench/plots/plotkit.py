"""画图脚本的公共部分：统一风格、读 CSV、按配置分组求均值和标准差、导出 PDF 和 PNG。

风格（规划书 9.7、11.3 节）：白底，字体 Noto Sans CJK SC，一种主色加灰阶（主色给「天枢完整」，
也就是每张图里排在最后的配置，对照组用灰色），图里不写标题，误差线是多次运行的标准差。
"""

from __future__ import annotations

import argparse
import csv
import math
import statistics
import sys
from collections.abc import Callable, Iterable
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib import font_manager  # noqa: E402
from matplotlib.ticker import PercentFormatter  # noqa: E402

RESULTS = Path(__file__).resolve().parents[1] / "results"

MAIN = "#2f6db5"  # 主色
MAIN_LIGHT = "#a9c6e8"  # 主色的浅色，堆叠柱的另一段
GRAYS = ["#6b7280", "#9ca3af", "#c4c9d1", "#4b5563", "#e1e4e8"]
INK = "#1f2328"
# 误差线：深灰细线，比纯黑柔和
ERR = {"elinewidth": 0.8, "ecolor": "#4b5563", "capsize": 3}

_FONTS = ["Noto Sans CJK SC", "Noto Sans CJK JP", "Noto Sans CJK", "Source Han Sans SC", "WenQuanYi Zen Hei"]


def setup() -> None:
    have = {f.name for f in font_manager.fontManager.ttflist}
    family = [f for f in _FONTS if f in have] + ["DejaVu Sans"]
    plt.rcParams.update(
        {
            "font.family": "sans-serif",
            "font.sans-serif": family,
            "axes.unicode_minus": False,
            "axes.spines.top": False,
            "axes.spines.right": False,
            "axes.edgecolor": "#9ca3af",
            "axes.labelcolor": INK,
            "xtick.color": INK,
            "ytick.color": INK,
            "axes.grid": True,
            "axes.grid.axis": "y",
            "grid.color": "#e5e7eb",
            "grid.linewidth": 0.6,
            "axes.axisbelow": True,
            "font.size": 9,
            "legend.frameon": False,
            "figure.facecolor": "white",
            "savefig.facecolor": "white",
            "pdf.fonttype": 42,  # PDF 里嵌 TrueType，文档里能选中文字
        }
    )


def colors(n: int) -> list[str]:
    """n 个系列的颜色：最后一个用主色，前面的依次用灰阶。"""
    return [GRAYS[i % len(GRAYS)] for i in range(n - 1)] + [MAIN] if n else []


def num(v) -> float | None:
    try:
        x = float(v)
    except (TypeError, ValueError):
        return None
    return None if math.isnan(x) else x


def load(path: Path, exp: str) -> list[dict]:
    """读汇总 CSV 里某个实验成功运行的行（status 为 ok 或者没写）。"""
    if not path.exists():
        return []
    with path.open(encoding="utf-8") as fh:
        return [r for r in csv.DictReader(fh) if r.get("exp") == exp and r.get("status", "ok") in ("ok", "")]


def ordered(rows: Iterable[dict], key: str) -> list[str]:
    """某一列出现过的取值，按第一次出现的顺序（run.py 按 YAML 里 grid 的顺序跑，所以就是配置的顺序）。"""
    seen: list[str] = []
    for r in rows:
        v = r.get(key, "")
        if v not in seen:
            seen.append(v)
    return seen


def sort_numeric(values: list[str]) -> list[str]:
    return sorted(values, key=lambda v: (num(v) is None, num(v) or 0, v))


def stat(values: Iterable[float | None]) -> tuple[float, float, int]:
    """均值、标准差（只有一个值时为 0）、样本数；忽略空值。"""
    xs = [x for x in values if x is not None]
    if not xs:
        return math.nan, 0.0, 0
    return statistics.fmean(xs), statistics.stdev(xs) if len(xs) > 1 else 0.0, len(xs)


def metric(rows: list[dict], col: str, by: str = "config") -> dict[str, tuple[float, float, int]]:
    """按 by 分组，对 col 求 (均值, 标准差, n)。"""
    return {g: stat(num(r.get(col)) for r in rows if r.get(by, "") == g) for g in ordered(rows, by)}


def rate_by_seed(rows: list[dict], col: str = "success") -> tuple[float, float, int]:
    """比率类指标（成功率）：先算每个种子的比率，再对种子求均值和标准差，误差线反映重复之间的波动。"""
    per: dict[str, list[float]] = {}
    for r in rows:
        x = num(r.get(col))
        if x is not None:
            per.setdefault(r.get("seed", ""), []).append(x)
    return stat(statistics.fmean(v) for v in per.values())


def has(rows: list[dict], col: str) -> bool:
    return any(num(r.get(col)) is not None for r in rows)


def bars(ax, rows: list[dict], col: str, ylabel: str, by: str = "config", log: bool = False, fmt: str = "{:.3g}"):
    """每组一根柱子，误差线是标准差，柱顶写均值。"""
    m = metric(rows, col, by)
    names = list(m)
    means = [m[g][0] for g in names]
    errs = [m[g][1] for g in names]
    xs = range(len(names))
    ax.bar(xs, means, yerr=errs, color=colors(len(names)), width=0.6, error_kw=ERR)
    ax.set_xticks(list(xs), names)
    ax.set_ylabel(ylabel)
    if log:
        ax.set_yscale("log")
    for x, y, e in zip(xs, means, errs, strict=True):
        if not math.isnan(y):
            ax.annotate(fmt.format(y), (x, y + e), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=7)
    return m


def lines(ax, rows: list[dict], xcol: str, col: str, ylabel: str, xlabel: str, rate: bool = False):
    """横轴是数值参数（N、故障概率），每个配置一条线，误差线是标准差。"""
    configs = ordered(rows, "config")
    for cfg, c in zip(configs, colors(len(configs)), strict=True):
        sub = [r for r in rows if r.get("config") == cfg]
        xs = sort_numeric(ordered(sub, xcol))
        pts = [
            rate_by_seed([r for r in sub if r.get(xcol) == x], col)
            if rate
            else stat(num(r.get(col)) for r in sub if r.get(xcol) == x)
            for x in xs
        ]
        ax.errorbar(
            [num(x) for x in xs],
            [p[0] for p in pts],
            yerr=[p[1] for p in pts],
            label=cfg,
            color=c,
            marker="o",
            markersize=3.5,
            linewidth=1.4,
            capsize=3,
            elinewidth=0.8,
        )
    ax.set_xlabel(xlabel)
    ax.set_ylabel(ylabel)
    ax.grid(axis="x", visible=False)
    if len(configs) > 1:
        ax.legend()


def clip01(pts: list[tuple[float, float, int]]) -> list[list[float]]:
    """比率的误差线截在 0 到 1 之间（非对称 yerr）。"""
    return [[min(m, s) for m, s, _ in pts], [min(1 - m, s) for m, s, _ in pts]]


def percent(ax) -> None:
    """纵轴按百分比显示（数据是 0 到 1 的比率）。"""
    ax.yaxis.set_major_formatter(PercentFormatter(1.0))


def save(fig, out: Path, name: str) -> list[Path]:
    out.mkdir(parents=True, exist_ok=True)
    paths = [out / f"{name}.pdf", out / f"{name}.png"]
    fig.savefig(paths[0], bbox_inches="tight")
    fig.savefig(paths[1], dpi=300, bbox_inches="tight")
    plt.close(fig)
    return paths


def figure(ncols: int = 1, width: float = 3.4):
    """单栏图宽 3.4 英寸；多面板时每个面板 3 英寸。"""
    fig, axes = plt.subplots(1, ncols, figsize=(max(width, 3.0 * ncols), 2.4), squeeze=False)
    return fig, list(axes[0])


def main(exp: str, name: str, draw: Callable[[list[dict]], object], argv=None) -> int:
    """每个画图脚本的入口：读 CSV → draw(rows) 返回 figure → 存 PDF 和 PNG。没有数据时跳过，返回 2。"""
    ap = argparse.ArgumentParser(description=f"画 {name}")
    ap.add_argument("--csv", default=str(RESULTS / "results.csv"))
    ap.add_argument("--out", default=str(RESULTS / "figs"))
    a = ap.parse_args(argv)
    setup()
    rows = load(Path(a.csv), exp)
    if not rows:
        print(f"{name}：{a.csv} 里没有 {exp} 的结果，跳过")
        return 2
    fig = draw(rows)
    paths = save(fig, Path(a.out), name)
    print(f"{name}：{len(rows)} 行 → {paths[0]}")
    return 0


if __name__ == "__main__":
    sys.exit("这是公共模块，运行 make_all.py 或某个 E*_*.py")
