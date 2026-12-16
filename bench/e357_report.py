"""bench/e357_report.py：E3、E5、E7 正式报告的表和图（docs/notes/2026-12-16-E?正式.md）。

只读 docs/notes/w4-data/ 下归档的 CSV，打印报告里的 Markdown 表，图写到同一目录（PDF 和 PNG）：

    .venv/bin/python bench/e357_report.py e3   # E3-raw.csv、E3-docker-daemon.csv        → E3_startup.pdf/png
    .venv/bin/python bench/e357_report.py e5   # E5.csv、E5-handle-len.csv                → E5_bytes.pdf/png
    .venv/bin/python bench/e357_report.py e7   # E7-noop.csv、E7-bpf-raw.csv、E7-scene.csv → E7_overhead.pdf/png

统计口径：中位数和 P95（样本分位线性插值，和 w4-e1-e8.md 一样）；图上柱高是中位数，误差线从 P5 到 P95。
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import statistics
import sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "bench" / "plots"))
import plotkit as pk  # noqa: E402
from matplotlib.ticker import NullFormatter  # noqa: E402

DATA = ROOT / "docs" / "notes" / "w4-data"


def read(name: str) -> list[dict]:
    with (DATA / name).open(encoding="utf-8") as fh:
        return [r for r in csv.DictReader(fh) if not next(iter(r.values()), "").startswith("#")]


def q(xs: list[float], p: float) -> float:
    """样本分位，线性插值（numpy 默认的 linear）。"""
    xs = sorted(xs)
    if len(xs) == 1:
        return xs[0]
    k = (len(xs) - 1) * p
    lo = int(k)
    hi = min(lo + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (k - lo)


def med(xs: list[float]) -> float:
    return statistics.median(xs)


def bar_panel(ax, names: list[str], groups: list[list[float]], ylabel: str, log: bool = False, fmt: str = "{:.3g}"):
    """柱高中位数，误差线 P5–P95，柱顶写中位数。"""
    meds = [med(g) for g in groups]
    lo = [m - q(g, 0.05) for m, g in zip(meds, groups, strict=True)]
    hi = [q(g, 0.95) - m for m, g in zip(meds, groups, strict=True)]
    x = range(len(names))
    ax.bar(x, meds, color=pk.colors(len(names)), width=0.6, yerr=[lo, hi], error_kw=pk.ERR)
    ax.set_xticks(list(x), names)
    ax.set_ylabel(ylabel)
    if log:
        ax.set_yscale("log")
    for i, m in enumerate(meds):
        ax.annotate(fmt.format(m), (i, m), textcoords="offset points", xytext=(0, 3), ha="center", fontsize=8)


def save(fig, name: str) -> None:
    for ext in ("pdf", "png"):
        fig.savefig(DATA / f"{name}.{ext}", dpi=200, bbox_inches="tight")
    print(f"\n图：{DATA / name}.pdf / .png")


# ---------------- E3 ----------------
E3_ORDER = ["L0-host", "L1", "Docker", "L3-restore", "L3-cold"]
E3_LABEL = {
    "L0-host": "不进沙箱",
    "L1": "L1 bwrap",
    "Docker": "Docker",
    "L3-restore": "L3 快照恢复",
    "L3-cold": "L3 冷启动",
}


def e3() -> None:
    by: dict[tuple[str, str], list[float]] = defaultdict(list)
    per_round: dict[tuple[str, str, str], list[float]] = defaultdict(list)
    for r in read("E3-raw.csv"):
        v = float(r["value"])
        by[(r["config"], r["metric"])].append(v)
        per_round[(r["config"], r["metric"], r["seed"])].append(v)
    # L3 的「起来」和 L1、Docker 的「起来、执行、退出」口径不同：另算一列 ready + release，逐次相加
    for c in ("L3-cold", "L3-restore"):
        by[(c, "ready_plus_release")] = [a + b for a, b in zip(by[(c, "ready_ms")], by[(c, "release_ms")], strict=True)]
    lat = {c: by[(c, "start_latency_ms")] or by[(c, "ready_ms")] for c in E3_ORDER}

    def rounds(c: str, m: str) -> str:
        ms = [med(v) for (cc, mm, _), v in sorted(per_round.items()) if cc == c and mm == m]
        return f"{min(ms):.2f}–{max(ms):.2f}"

    print(
        "| 档 | 次数 | 启动延迟 中位 / P95（ms） | 5 轮各自中位数的范围（ms） | 起来再销毁 中位 / P95（ms） | 内存 中位 / P95（MB） |"  # noqa: E501
    )
    print("|---|---:|---:|---:|---:|---:|")
    for c in E3_ORDER:
        m = "start_latency_ms" if by[(c, "start_latency_ms")] else "ready_ms"
        xs = lat[c]
        both = by.get((c, "ready_plus_release")) or xs
        mem = by[(c, "mem_mb")]
        print(
            f"| {E3_LABEL[c]} | {len(xs)} | {med(xs):.2f} / {q(xs, 0.95):.2f} | {rounds(c, m)} "
            f"| {med(both):.2f} / {q(both, 0.95):.2f} | {med(mem):.2f} / {q(mem, 0.95):.2f}（{len(mem)} 次） |"
        )
    rel = {c: by[(c, "release_ms")] for c in ("L3-cold", "L3-restore")}
    for c, xs in rel.items():
        print(f"\n{E3_LABEL[c]} 销毁（Release）中位 {med(xs):.2f} ms，P95 {q(xs, 0.95):.2f} ms")
    try:
        d = [float(r["daemon_rss_mb"]) for r in read("E3-docker-daemon.csv")]
        print(f"dockerd + containerd 常驻内存（5 轮）中位 {med(d):.1f} MB，范围 {min(d):.1f}–{max(d):.1f} MB")
    except FileNotFoundError:
        pass
    r = med(lat["L3-cold"]) / med(lat["L3-restore"])
    print(f"L3 冷启动 / 快照恢复 = {r:.1f} 倍；快照恢复 / L1 = {med(lat['L3-restore']) / med(lat['L1']):.1f} 倍；")
    print(f"Docker / 快照恢复 = {med(lat['Docker']) / med(lat['L3-restore']):.1f} 倍")

    pk.setup()
    fig, (a1, a2) = pk.figure(2)
    names = [E3_LABEL[c] for c in E3_ORDER]
    bar_panel(a1, names, [lat[c] for c in E3_ORDER], "启动延迟（毫秒，对数轴）", log=True)
    bar_panel(a2, names, [by[(c, "mem_mb")] for c in E3_ORDER], "空闲沙箱常驻内存（MB）")
    for a in (a1, a2):
        a.tick_params(axis="x", labelrotation=20)
    fig.tight_layout()
    save(fig, "E3_startup")


# ---------------- E5 ----------------
SCEN = {"swe": "场景一", "data": "场景二"}


def e5() -> None:
    rows = [r for r in read("E5.csv") if r.get("status", "ok") == "ok"]
    fails = sum(r.get("success") != "1" for r in rows)
    print(f"{len(rows)} 次运行，success=0 的 {fails} 次")
    cell: dict[tuple[str, str, str], dict[str, set]] = defaultdict(lambda: defaultdict(set))
    for r in rows:
        for k in ("msg_bytes", "msg_tokens", "tokens_prompt"):
            cell[(r["scenario"], r["task"], r["config"])][k].add(int(r[k]))
    det = all(len(s) == 1 for d in cell.values() for s in d.values())
    print(f"同一任务、同一档 5 个种子的 msg_bytes、msg_tokens、tokens_prompt 完全相同：{det}")

    def one(s, t, c, k):
        return statistics.median(cell[(s, t, c)][k])

    print("\n| 场景 | 任务 | B0 字节 | 天枢字节 | 倍数 | B0 token | 天枢 token | 倍数 | prompt token（B0 / 天枢） |")
    print("|---|---|---:|---:|---:|---:|---:|---:|---:|")
    summary = {}
    for s in ("swe", "data"):
        tasks = sorted({t for (ss, t, _) in cell if ss == s})
        rb, rt = [], []
        for t in tasks:
            b0b, shb = one(s, t, "B0", "msg_bytes"), one(s, t, "share", "msg_bytes")
            b0t, sht = one(s, t, "B0", "msg_tokens"), one(s, t, "share", "msg_tokens")
            rb.append(b0b / shb)
            rt.append(b0t / sht)
            print(
                f"| {SCEN[s]} | {t} | {b0b:,.0f} | {shb:,.0f} | {b0b / shb:.1f} | {b0t:,.0f} | {sht:,.0f} "
                f"| {b0t / sht:.1f} | {one(s, t, 'B0', 'tokens_prompt'):,.0f} / {one(s, t, 'share', 'tokens_prompt'):,.0f} |"  # noqa: E501
            )
        summary[s] = (rb, rt, tasks)
    print("\n| 场景 | 字节倍数 中位（范围） | token 倍数 中位（范围） | 总字节 B0 / 天枢 | 总 token B0 / 天枢 |")
    print("|---|---:|---:|---:|---:|")
    for s, (rb, rt, tasks) in summary.items():
        tb = sum(one(s, t, "B0", "msg_bytes") for t in tasks) / sum(one(s, t, "share", "msg_bytes") for t in tasks)
        tt = sum(one(s, t, "B0", "msg_tokens") for t in tasks) / sum(one(s, t, "share", "msg_tokens") for t in tasks)
        print(
            f"| {SCEN[s]} | {med(rb):.1f}（{min(rb):.1f}–{max(rb):.1f}） | {med(rt):.1f}（{min(rt):.1f}–{max(rt):.1f}） "  # noqa: E501
            f"| {tb:.1f} | {tt:.1f} |"
        )

    # 句柄长度对照
    hl = read("E5-handle-len.csv")
    print(
        "\n| 任务 | B0 字节 | 句柄 16 字节（12.03 假 tianshud） | 倍数 | 句柄 64 字节（同一假 tianshud） | 倍数 | 真 tianshud（本次 share） |"  # noqa: E501
    )
    print("|---|---:|---:|---:|---:|---:|---:|")
    h = {(r["handle"], r["task"]): int(r["msg_bytes"]) for r in hl}
    for t in summary["swe"][2]:
        b0 = one("swe", t, "B0", "msg_bytes")
        print(
            f"| {t} | {b0:,.0f} | {h[('id16', t)]:,} | {b0 / h[('id16', t)]:.1f} | {h[('id64', t)]:,} "
            f"| {b0 / h[('id64', t)]:.1f} | {one('swe', t, 'share', 'msg_bytes'):,.0f} |"
        )

    pk.setup()
    fig, axes = pk.figure(2)
    for ax, (k, label) in zip(
        axes, (("msg_bytes", "传输字节数（对数轴）"), ("msg_tokens", "传输 token 数（对数轴）")), strict=True
    ):
        tasks = [(s, t) for s in ("swe", "data") for t in summary[s][2]]
        x = list(range(len(tasks)))
        w = 0.38
        for j, (c, name) in enumerate((("B0", "B0 原样传正文"), ("share", "天枢传句柄"))):
            ys = [one(s, t, c, k) for s, t in tasks]
            ax.bar([i + (j - 0.5) * w for i in x], ys, width=w, color=pk.colors(2)[j], label=name)
        ax.set_yscale("log")
        ax.set_ylim(100, None)
        ax.yaxis.set_minor_formatter(NullFormatter())
        ax.set_xticks(x, [t for _, t in tasks], rotation=45, ha="right")
        ax.set_ylabel(label)
        ax.axvline(len(summary["swe"][2]) - 0.5, color="#c4c9d1", lw=0.8, ls="--")
    fig.legend(*axes[0].get_legend_handles_labels(), loc="upper center", ncol=2, fontsize=8, bbox_to_anchor=(0.5, 1.06))
    fig.tight_layout()
    save(fig, "E5_bytes")


# ---------------- E7 ----------------
def e7() -> None:
    noop = [r for r in read("E7-noop.csv") if r.get("status", "ok") == "ok"]
    print("| 档 | 轮数 | 均值 中位（范围） | p50 中位 | p95 中位 | p99 中位 |")
    print("|---|---:|---:|---:|---:|---:|")
    agg = {}
    for c in ("baseline", "tianshud"):
        rs = [r for r in noop if r["config"] == c]
        col = {
            k: [float(r[k]) for r in rs] for k in ("latency_us", "latency_us_p50", "latency_us_p95", "latency_us_p99")
        }
        agg[c] = col
        m = col["latency_us"]
        print(
            f"| {c} | {len(rs)} | {med(m):.1f}（{min(m):.1f}–{max(m):.1f}） μs | {med(col['latency_us_p50']):.1f} μs "
            f"| {med(col['latency_us_p95']):.1f} μs | {med(col['latency_us_p99']):.1f} μs |"
        )
    d = med(agg["tianshud"]["latency_us"]) - med(agg["baseline"]["latency_us"])
    print(f"tianshud 比下限多 {d:.1f} μs（均值的中位数之差）")

    bpf = read("E7-bpf-raw.csv")
    g: dict[tuple[str, str], list[float]] = defaultdict(list)
    for r in bpf:
        g[(r["workload"], r["mode"])].append(float(r["us_per_op"]))
    modes = ("off", "loaded_unmanaged", "loaded_managed")
    print("\n| 负载 | 不加载 中位 / P95 | 加载、不受管 中位 / P95 | 加载且受管 中位 / P95 |")
    print("|---|---:|---:|---:|")
    for wl, name in (("exec", "fork+exec /bin/true（μs/次）"), ("open_write", "以写方式打开文件（μs/次）")):
        base = med(g[(wl, "off")])
        cells = []
        for m in modes:
            xs = g[(wl, m)]
            pct = "" if m == "off" else f"（{(med(xs) / base - 1) * 100:+.1f}%）"
            cells.append(f"{med(xs):.3f}{pct} / {q(xs, 0.95):.3f}")
        print(f"| {name}，{len(g[(wl, 'off')])} 次 | " + " | ".join(cells) + " |")

    scene = [r for r in read("E7-scene.csv") if r.get("status", "ok") == "ok"]
    allr = read("E7-scene.csv")
    print(
        f"\n场景级：{len(allr)} 行，status=ok {len(scene)} 行，success=1 {sum(r['success'] == '1' for r in scene)} 行"
    )
    ms: dict[tuple[str, str], list[float]] = defaultdict(list)
    for r in scene:
        ms[(r["task"], r["config"])].append(float(r["makespan_s"]))
    tasks = sorted({t for t, _ in ms}, key=lambda t: (t.startswith("data"), t))
    print("\n| 任务 | 探针关 中位（s） | 探针开 中位（s） | 差 |")
    print("|---|---:|---:|---:|")
    diffs = defaultdict(list)
    for t in tasks:
        off, on = med(ms[(t, "probe-off")]), med(ms[(t, "probe-on")])
        diffs["swe" if not t.startswith("data") else "data"].append(on / off - 1)
        print(f"| {t} | {off:.2f} | {on:.2f} | {(on / off - 1) * 100:+.1f}% |")
    for s, ds in diffs.items():
        print(f"{SCEN[s]}：逐任务差的中位 {med(ds) * 100:+.1f}%，范围 {min(ds) * 100:+.1f}% 到 {max(ds) * 100:+.1f}%")
    tot = {c: sum(float(r["makespan_s"]) for r in scene if r["config"] == c) for c in ("probe-off", "probe-on")}
    print(
        f"全部 50 次总时间之和：关 {tot['probe-off']:.1f} s，开 {tot['probe-on']:.1f} s，差 {(tot['probe-on'] / tot['probe-off'] - 1) * 100:+.1f}%"  # noqa: E501
    )
    # 配对：同任务同种子
    pair = {(r["task"], r["seed"], r["config"]): float(r["makespan_s"]) for r in scene}
    pd = [
        pair[(t, s, "probe-on")] / pair[(t, s, "probe-off")] - 1
        for (t, s, c) in pair
        if c == "probe-off" and (t, s, "probe-on") in pair
    ]
    print(
        f"同任务同种子配对 {len(pd)} 对：差的中位 {med(pd) * 100:+.1f}%，P5 {q(pd, 0.05) * 100:+.1f}%，P95 {q(pd, 0.95) * 100:+.1f}%"  # noqa: E501
    )

    same = sum(pair[(t, s, "probe-on")] == pair[(t, s, "probe-off")] for (t, s, c) in pair if c == "probe-off")
    print(f"makespan 相同的配对 {same} / {len(pd)}（makespan 分辨率 200 ms）")
    # wall_s：arm.py 一次运行的墙钟，probe-on 还含一次 tsbpf unload+load+unload
    wall: dict[tuple[str, str], list[float]] = defaultdict(list)
    for r in scene:
        wall[(r["task"], r["config"])].append(float(r["wall_s"]))
    wp = {(r["task"], r["seed"], r["config"]): float(r["wall_s"]) for r in scene}
    wd = [wp[(t, s, "probe-on")] - wp[(t, s, "probe-off")] for (t, s, c) in wp if c == "probe-off"]
    print(
        f"wall_s 配对差（开 − 关）{len(wd)} 对：中位 {med(wd) * 1000:+.0f} ms，P5 {q(wd, 0.05) * 1000:+.0f} ms，"
        f"P95 {q(wd, 0.95) * 1000:+.0f} ms"
    )
    for sc in ("swe", "data"):
        o = [float(r["wall_s"]) for r in scene if r["scenario"] == sc and r["config"] == "probe-off"]
        n = [float(r["wall_s"]) for r in scene if r["scenario"] == sc and r["config"] == "probe-on"]
        print(f"{SCEN[sc]} wall_s 中位：关 {med(o):.3f} s，开 {med(n):.3f} s")

    pk.setup()
    fig, axes = pk.figure(3)
    bar_panel(
        axes[0],
        ["Go 下限", "tianshud"],
        [agg[c]["latency_us"] for c in ("baseline", "tianshud")],
        "空操作往返均值（μs）",
        fmt="{:.1f}",
    )
    x = list(range(2))
    w = 0.26
    for j, m in enumerate(modes):
        ys = [med(g[(wl, m)]) / med(g[(wl, "off")]) for wl in ("exec", "open_write")]
        axes[1].bar(
            [i + (j - 1) * w for i in x],
            ys,
            width=w,
            color=pk.colors(3)[j],
            label=("不加载", "加载、不受管", "加载且受管")[j],
        )
    axes[1].set_xticks(x, ["fork+exec", "写打开文件"])
    axes[1].set_ylabel("每次操作耗时（相对不加载）")
    axes[1].set_ylim(0.8, None)
    axes[1].legend(fontsize=7, loc="upper left")
    xs = list(range(len(tasks)))
    for j, c in enumerate(("probe-off", "probe-on")):
        axes[2].bar(
            [i + (j - 0.5) * 0.38 for i in xs],
            [med(wall[(t, c)]) for t in tasks],
            width=0.38,
            color=pk.colors(2)[j],
            label=("探针关", "探针开")[j],
        )
    axes[2].set_xticks(xs, tasks, rotation=45, ha="right")
    axes[2].set_ylabel("一次运行的墙钟时间（秒）")
    axes[2].set_ylim(0, 2.6)
    axes[2].legend(fontsize=7, loc="upper right", ncol=2)
    fig.tight_layout()
    save(fig, "E7_overhead")


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("exp", choices=["e3", "e5", "e7"])
    a = ap.parse_args(argv)
    {"e3": e3, "e5": e5, "e7": e7}[a.exp]()
    return 0


if __name__ == "__main__":
    sys.exit(main())
