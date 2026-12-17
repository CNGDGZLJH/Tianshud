"""答辩 PPT 用的图：python docs/slides/make_figs.py（在仓库根目录运行）。

数字的出处写在每个函数的注释里，和 docs/design-ch10-evaluation.md 一致：
能从仓库里的 CSV 读的就读 CSV（E1、E3、E5、E7、E8），只在章节表格里有的直接抄表并注明表号。
输出到 docs/slides/figs/，PNG，200 dpi。
"""

from __future__ import annotations

import csv
import statistics
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib import font_manager  # noqa: E402
from matplotlib.patches import FancyArrowPatch, FancyBboxPatch, Patch  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
OUT = Path(__file__).resolve().parent / "figs"
NOTES = ROOT / "docs" / "notes"

PRIMARY = "#1F4E8C"
PRIMARY_LIGHT = "#8FAAD0"
GREY = "#9CA3AF"
GREY_DARK = "#4B5563"
GREY_LIGHT = "#E5E7EB"
TEXT = "#1F2933"

# matplotlib 认不出 linux 上的 Source Han Sans SC（字形相同的 Noto Sans CJK SC 可以）
FONT_CANDIDATES = ["Source Han Sans SC", "Noto Sans CJK SC", "Microsoft YaHei"]


def setup_font() -> None:
    names = {f.name for f in font_manager.fontManager.ttflist}
    family = next((n for n in FONT_CANDIDATES if n in names), None)
    if family is None:
        raise SystemExit(f"找不到中文字体（试过 {FONT_CANDIDATES}）")
    plt.rcParams.update(
        {
            "font.family": family,
            "font.size": 13,
            "axes.edgecolor": GREY,
            "axes.labelcolor": TEXT,
            "axes.titlesize": 14,
            "axes.titleweight": "bold",
            "axes.titlecolor": TEXT,
            "xtick.color": GREY_DARK,
            "ytick.color": GREY_DARK,
            "axes.spines.top": False,
            "axes.spines.right": False,
            "axes.unicode_minus": False,
            "savefig.dpi": 200,
            "savefig.bbox": "tight",
            "savefig.facecolor": "white",
        }
    )


def read_csv(path: Path) -> list[dict]:
    with open(path, newline="", encoding="utf-8") as f:
        return list(csv.DictReader(f))


def label_bars(ax, bars, fmt="{:g}", pad=3, inside=False, color=TEXT, size=12):
    for b in bars:
        h = b.get_height()
        ax.annotate(
            fmt.format(h),
            (b.get_x() + b.get_width() / 2, h),
            xytext=(0, pad),
            textcoords="offset points",
            ha="center",
            va="bottom",
            fontsize=size,
            color=color,
        )


# ---------------------------------------------------------------- E1
def fig_e1() -> None:
    """E1：docs/notes/w4-data/E1.csv（!62 的 80 轮，openEuler 26.09 物理机）。

    只画 50 个 Agent 的两档内存：左边 512 MiB 的 OOM 击杀（5 个种子合计），
    右边两档内存的总完成时间中位数。与表 4.4、10.5 节一致。
    """
    rows = read_csv(NOTES / "w4-data" / "E1.csv")
    arms = [("fifo", "FIFO"), ("critical", "关键路径"), ("admission", "加准入\n与 PSI"), ("scx", "再加\nsched_ext")]

    def pick(arm, mem):
        return [r for r in rows if r["config"] == f"{arm}-n50-m{mem}"]

    oom = [sum(int(r["oom"]) for r in pick(a, 512)) for a, _ in arms]
    med512 = [statistics.median(float(r["makespan_s"]) for r in pick(a, 512)) for a, _ in arms]
    med2048 = [statistics.median(float(r["makespan_s"]) for r in pick(a, 2048)) for a, _ in arms]
    assert oom == [9, 9, 0, 0], oom  # 和 10.5 节核对

    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(10, 5.6), gridspec_kw={"width_ratios": [1, 1.5]})
    x = range(len(arms))
    colors = [GREY, GREY, PRIMARY, PRIMARY]
    b = ax1.bar(x, oom, color=colors, width=0.6)
    label_bars(ax1, b, "{:.0f}")
    ax1.set_xticks(list(x), [n for _, n in arms], fontsize=11)
    ax1.set_ylim(0, 11)
    ax1.set_title("OOM 击杀（512 MiB，5 轮合计）", loc="left")
    ax1.set_yticks([])
    ax1.spines["left"].set_visible(False)

    w = 0.38
    xs = list(x)
    b1 = ax2.bar([i - w / 2 for i in xs], med512, w, color=[GREY, GREY, PRIMARY, PRIMARY], label="512 MiB")
    b2 = ax2.bar(
        [i + w / 2 for i in xs],
        med2048,
        w,
        color="white",
        edgecolor=[GREY, GREY, PRIMARY, PRIMARY],
        hatch="////",
        linewidth=1.2,
        label="2048 MiB",
    )
    label_bars(ax2, b1, "{:.0f}", size=11)
    label_bars(ax2, b2, "{:.0f}", size=11, color=GREY_DARK)
    ax2.set_xticks(xs, [n for _, n in arms], fontsize=11)
    ax2.set_ylim(0, 420)
    ax2.set_title("总完成时间中位数（秒）", loc="left")
    ax2.legend(frameon=False, fontsize=11, loc="upper left")
    fig.text(
        0.01,
        -0.03,
        "数据：E1，50 个 Agent，每档 5 个种子；openEuler 26.09 物理机（docs/notes/w4-data/E1.csv）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e1.png")
    plt.close(fig)


# ---------------------------------------------------------------- 路线二、三
def fig_routes() -> None:
    """单核 CPU 竞争（表 4.3）：关键任务完成时间。两行不是同一台机器、同一轮，不能互比。"""
    fig, ax = plt.subplots(figsize=(6.0, 5.4))
    groups = [
        ("路线三 cpu.weight 800/10\nopenEuler 24.03 虚拟机，三轮中位", 4.41, 0.46),
        ("路线二 sched_ext\n6.18.48-schedx2，单次", 4.436, 1.901),
    ]
    y = [1, 0]
    h = 0.34
    for yi, (_name, base, ts) in zip(y, groups, strict=False):
        ax.barh(yi + h / 2, base, h, color=GREY)
        ax.barh(yi - h / 2, ts, h, color=PRIMARY)
        ax.text(base + 0.08, yi + h / 2, f"默认 {base:g} s", va="center", fontsize=11, color=GREY_DARK)
        ax.text(ts + 0.08, yi - h / 2, f"天枢 {ts:g} s", va="center", fontsize=11, color=PRIMARY, fontweight="bold")
    ax.set_yticks(y, [g[0] for g in groups], fontsize=10.5)
    ax.set_xlim(0, 5.6)
    ax.set_xticks([])
    ax.spines["bottom"].set_visible(False)
    ax.set_title("单核：1 个关键任务对 10 个后台任务", loc="left")
    fig.text(0.01, -0.04, "两行不是同机同轮测量，不能比较两条路线（表 4.3）", fontsize=9.5, color=GREY_DARK)
    fig.tight_layout()
    fig.savefig(OUT / "routes.png")
    plt.close(fig)


# ---------------------------------------------------------------- E2
def fig_e2() -> None:
    """E2 正式：docs/notes/w4-data/E2-summary.csv、E2-restart-split.csv（12-17，Qwen3-8B-AWQ，oe 虚拟机，表 10.3）。"""
    summ = {(r["scenario"], r["config"]): r for r in read_csv(NOTES / "w4-data" / "E2-summary.csv") if "pairs" not in r}
    split = read_csv(NOTES / "w4-data" / "E2-restart-split.csv")
    arms = ["B0", "share", "stable", "swap", "affinity"]
    names = ["B0", "共享", "+稳定\n前缀", "+换出", "+亲和"]
    colors = [GREY] + [PRIMARY] * 4
    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(9.6, 4.2))
    xs = range(len(arms))
    tot = [float(summ[("data", a)]["prompt_mean"]) / 1000 for a in arms]
    bars = ax1.bar(xs, tot, color=colors, width=0.62)
    for b, a in zip(bars, arms, strict=True):
        r = summ[("data", a)]
        ax1.annotate(
            f"{b.get_height():.1f}K\n成功 {r['success']}/25",
            (b.get_x() + b.get_width() / 2, b.get_height()),
            xytext=(0, 3),
            textcoords="offset points",
            ha="center",
            fontsize=10,
            color=TEXT,
        )
    ax1.set_xticks(list(xs), names, fontsize=10)
    ax1.set_ylim(0, max(tot) * 1.35)
    ax1.set_yticks([])
    ax1.spines["left"].set_visible(False)
    ax1.set_title("场景二：每次运行的 prompt token", loc="left", fontsize=12)
    first, extra = [], []
    for a in arms:
        if a == "B0":
            first.append(float(summ[("swe", a)]["prompt_mean"]) / 1000)
            extra.append(0.0)
            continue
        rows = [r for r in split if r["config"] == a and not r["task"].startswith("data")]
        first.append(statistics.mean(int(r["prompt_gen1"]) for r in rows) / 1000)
        extra.append(statistics.mean(int(r["prompt_after_restart"]) for r in rows) / 1000)
    ax2.bar(xs, first, color=colors, width=0.62)
    ax2.bar(xs, extra, bottom=first, color=GREY_LIGHT, width=0.62)
    for x, f, e in zip(xs, first, extra, strict=True):
        ax2.annotate(f"{f + e:.0f}K", (x, f + e), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=10)
    ax2.set_xticks(list(xs), names, fontsize=10)
    ax2.set_ylim(0, max(f + e for f, e in zip(first, extra, strict=True)) * 1.2)
    ax2.set_yticks([])
    ax2.spines["left"].set_visible(False)
    handles = [Patch(color=PRIMARY, label="天枢首代（第一次重启前）"), Patch(color=GREY_LIGHT, label="重启以后")]
    ax2.legend(handles=handles, loc="upper right", fontsize=9, frameon=False)
    ax2.set_title("场景一：两边 0/25，重启放大 token", loc="left", fontsize=12)
    fig.text(
        0.01,
        -0.04,
        "正式 E2：5 任务 × 5 种子 × 5 档，Qwen3-8B-AWQ 关思考、温度 0（种子几乎逐字重复），"
        "openEuler 24.03 虚拟机（表 10.3）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e2.png")
    plt.close(fig)


# ---------------------------------------------------------------- E3
def fig_e3() -> None:
    """E3 正式：docs/notes/w4-data/E3-raw.csv（12.16，openEuler 24.03 SP3 虚拟机，嵌套 KVM，每档 100 次）。

    取启动延迟的中位数，和表 10.4 一致（0.48、1.71、133.4、25.8、879.4 ms）。
    """
    rows = read_csv(NOTES / "w4-data" / "E3-raw.csv")
    order = [
        ("L0-host", "不进沙箱"),
        ("L1", "L1 bubblewrap"),
        ("L3-restore", "L3 快照恢复"),
        ("Docker", "Docker 冷启动"),
        ("L3-cold", "L3 冷启动"),
    ]
    meds = []
    for key, _ in order:
        metric = "ready_ms" if key.startswith("L3") else "start_latency_ms"  # L3 只算到 tsagent 应答
        vals = [float(r["value"]) for r in rows if r["config"] == key and r["metric"] == metric]
        assert len(vals) == 100, (key, len(vals))
        meds.append(statistics.median(vals))

    fig, ax = plt.subplots(figsize=(7.2, 4.6))
    y = list(range(len(order)))[::-1]
    colors = [GREY_LIGHT, GREY, PRIMARY, GREY, GREY_DARK]
    ax.barh(y, meds, color=colors, height=0.55)
    ax.set_xscale("log")
    ax.set_xlim(0.1, 4000)
    for yi, m in zip(y, meds, strict=False):
        ax.text(m * 1.15, yi, f"{m:.3g} ms", va="center", fontsize=12, color=TEXT)
    ax.set_yticks(y, [n for _, n in order])
    ax.set_xlabel("启动延迟（毫秒，中位数，对数轴）")
    ax.set_title("沙箱启动延迟", loc="left")
    fig.text(
        0.01,
        -0.06,
        "E3：openEuler 24.03 SP3 虚拟机（嵌套 KVM），每档 5 轮 × 20 次（表 10.4，docs/notes/2026-12-16-E3正式.md）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e3.png")
    plt.close(fig)


# ---------------------------------------------------------------- E5
def fig_e5() -> None:
    """E5 正式：docs/notes/w4-data/E5.csv（12.16，真 tianshud + 模拟服务，100 次）。

    剧本固定，同一任务 5 个种子相同；柱高是 5 个任务的中位数，误差线是最小到最大（表 10.6）。
    """
    rows = read_csv(NOTES / "w4-data" / "E5.csv")

    def per_task(cfg, scen):
        by = {}
        for r in rows:
            if r["config"] == cfg and r["scenario"] == scen:
                by.setdefault(r["task"], set()).add(int(r["msg_bytes"]))
        assert all(len(v) == 1 for v in by.values()) and len(by) == 5, (cfg, scen, by)
        vals = sorted(v.pop() for v in by.values())
        return (statistics.median(vals), vals[0], vals[-1]), vals

    ts_cfg = next(c for c in {r["config"] for r in rows} if c != "B0")
    data = []
    for name, scen in (("场景二\n并行数据分析", "data"), ("场景一\n多 Agent 修 bug", "swe")):
        b0, _ = per_task("B0", scen)
        ts, _ = per_task(ts_cfg, scen)
        data.append((name, b0, ts))
    fig, ax = plt.subplots(figsize=(7.2, 3.9))
    w = 0.36
    for i, (_name, b0, ts) in enumerate(data):
        for dx, (m, lo, hi), c, lab in ((-w / 2, b0, GREY, "B0 传正文"), (w / 2, ts, PRIMARY, "天枢传句柄")):
            ax.bar(
                i + dx,
                m,
                w,
                color=c,
                label=lab if i == 0 else None,
                yerr=[[m - lo], [hi - m]],
                error_kw={"ecolor": GREY_DARK, "capsize": 4, "lw": 1},
            )
            ax.text(i + dx, hi + 200, f"{m:,.0f}", ha="center", fontsize=12, color=TEXT)
        ax.text(
            i,
            max(b0[2], ts[2]) + 1500,
            f"{b0[0] / ts[0]:.1f} 倍",
            ha="center",
            fontsize=14,
            fontweight="bold",
            color=PRIMARY,
        )
    ax.set_xticks([0, 1], [d[0] for d in data])
    ax.set_ylabel("字节")
    ax.set_ylim(0, 13500)
    ax.legend(frameon=False, loc="upper right")
    ax.set_title("每个任务 Agent 之间传输的字节", loc="left")
    fig.text(
        0.01,
        -0.05,
        "E5：各 5 个任务 × 5 个种子，柱高为任务中位数，误差线为最小到最大（表 10.6）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e5.png")
    plt.close(fig)


# ---------------------------------------------------------------- E7、E8（备用页）
def fig_e7() -> None:
    """E7 正式：docs/notes/w4-data/E7-noop.csv（12.16，openEuler 24.03 SP3 虚拟机，独占，5 轮 × 5000 次）。

    每个统计量取 5 轮的中位数，和表 10.8、E7 正式报告一致（均值 83.4 对 89.8 μs）。
    """
    rows = read_csv(NOTES / "w4-data" / "E7-noop.csv")
    cols = [("均值", "latency_us"), ("p50", "latency_us_p50"), ("p99", "latency_us_p99")]

    def med(cfg, col):
        vals = [float(r[col]) for r in rows if r["config"] == cfg]
        assert len(vals) == 5, (cfg, len(vals))
        return round(statistics.median(vals), 1)

    ts_cfg = next(c for c in {r["config"] for r in rows} if c != "baseline")
    base = [med("baseline", c) for _, c in cols]
    ts = [med(ts_cfg, c) for _, c in cols]
    fig, ax = plt.subplots(figsize=(6.2, 3.6))
    w = 0.36
    x = range(3)
    b1 = ax.bar([i - w / 2 for i in x], base, w, color=GREY, label="最小 Go 服务（对照）")
    b2 = ax.bar([i + w / 2 for i in x], ts, w, color=PRIMARY, label="tianshud")
    label_bars(ax, b1, "{:g}", size=11)
    label_bars(ax, b2, "{:g}", size=11)
    ax.set_xticks(list(x), [n for n, _ in cols])
    ax.set_ylabel("微秒")
    ax.set_ylim(0, 190)
    ax.legend(frameon=False, loc="upper left", fontsize=11)
    ax.set_title("一次「系统调用」往返（Unix socket）", loc="left")
    fig.text(
        0.01,
        -0.05,
        "E7：openEuler 24.03 SP3 虚拟机，独占测量，5 轮 × 5000 次取中位（表 10.8）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e7.png")
    plt.close(fig)


def fig_e8() -> None:
    """E8：docs/notes/w4-data/E8.csv（20 轮，openEuler 26.09 物理机）。"""
    rows = read_csv(NOTES / "w4-data" / "E8.csv")
    ns = [10, 50, 100, 200]
    thr = [statistics.median(float(r["throughput"]) for r in rows if r["config"] == f"n{n}") for n in ns]
    rss = [statistics.median(float(r["rss_mb"]) for r in rows if r["config"] == f"n{n}") for n in ns]
    fig, ax = plt.subplots(figsize=(6.2, 3.6))
    ax.plot(ns, thr, "-o", color=PRIMARY, lw=2)
    for n, t in zip(ns, thr, strict=False):
        ax.annotate(f"{t:.1f}", (n, t), xytext=(0, 8), textcoords="offset points", ha="center", fontsize=11)
    ax.set_xticks(ns)
    ax.set_xlabel("Agent 数")
    ax.set_ylabel("任务/分钟（中位数）")
    ax.set_ylim(0, 85)
    ax.set_title(f"吞吐；200 个 Agent 时 tianshud RSS {rss[-1]:.1f} MiB", loc="left")
    fig.text(
        0.01,
        -0.05,
        "E8：每档 5 个种子，openEuler 26.09 物理机（docs/notes/w4-data/E8.csv）",
        fontsize=9.5,
        color=GREY_DARK,
    )
    fig.tight_layout()
    fig.savefig(OUT / "e8.png")
    plt.close(fig)


# ---------------------------------------------------------------- 状态机
def fig_states() -> None:
    """ACB 状态机：迁移表照抄 internal/acb/acb.go 的 transitions。

    为了看得清，指向 FAILED 的边画成灰色虚线，指向 EXITED 的边不画、用文字说明。
    """
    transitions = {
        "NEW": ["READY", "EXITED"],
        "READY": ["THINKING", "WAITING", "SUSPENDED", "FAILED", "EXITED"],
        "THINKING": ["ACTING", "WAITING", "READY", "FAILED", "EXITED"],
        "ACTING": ["THINKING", "FAILED"],
        "WAITING": ["READY", "SUSPENDED", "FAILED", "EXITED"],
        "SUSPENDED": ["READY", "EXITED"],
        "FAILED": ["READY", "EXITED"],
    }
    pos = {
        "NEW": (0.0, 2.0),
        "READY": (2.5, 2.0),
        "THINKING": (5.2, 3.3),
        "ACTING": (8.0, 3.3),
        "WAITING": (5.2, 0.7),
        "SUSPENDED": (2.5, -0.4),
        "FAILED": (8.0, 0.7),
        "EXITED": (8.0, -0.9),
    }
    zh = {
        "NEW": "新建",
        "READY": "就绪",
        "THINKING": "等模型",
        "ACTING": "执行工具",
        "WAITING": "等消息",
        "SUSPENDED": "挂起（cgroup.freeze）",
        "FAILED": "失败",
        "EXITED": "退出",
    }
    fig, ax = plt.subplots(figsize=(9.2, 4.8))
    ax.set_xlim(-0.9, 9.0)
    ax.set_ylim(-1.5, 3.9)
    ax.axis("off")
    bw, bh = 1.7, 0.7
    main = {"READY", "THINKING", "ACTING"}
    boxes = {}
    for st, (x, y) in pos.items():
        fc = PRIMARY if st in main else "white"
        ec = PRIMARY if st in main else GREY
        p = FancyBboxPatch(
            (x - bw / 2, y - bh / 2),
            bw,
            bh,
            boxstyle="round,pad=0.02,rounding_size=0.12",
            fc=fc,
            ec=ec,
            lw=1.4,
            zorder=3,
        )
        ax.add_patch(p)
        boxes[st] = p
        c = "white" if st in main else TEXT
        ax.text(x, y + 0.12, st, ha="center", va="center", fontsize=11, fontweight="bold", color=c, zorder=4)
        ax.text(x, y - 0.17, zh[st], ha="center", va="center", fontsize=9, color=c, zorder=4)
    for a, bs in transitions.items():
        for b in bs:
            if b == "EXITED" and a != "FAILED":
                continue
            both = a in transitions.get(b, []) and b != "FAILED" and a != "FAILED"
            fail = b == "FAILED" or a == "FAILED"
            rad = 0.2 if both else (-0.25 if (a, b) == ("FAILED", "READY") else 0.0)
            arr = FancyArrowPatch(
                pos[a],
                pos[b],
                patchA=boxes[a],
                patchB=boxes[b],
                arrowstyle="-|>",
                mutation_scale=14,
                connectionstyle=f"arc3,rad={rad}",
                color=GREY if fail else GREY_DARK,
                ls="--" if fail else "-",
                lw=1.2,
                zorder=2,
            )
            ax.add_patch(arr)
    ax.text(6.6, 1.35, "崩溃、OOM", fontsize=9, color=GREY_DARK, rotation=0)
    ax.text(3.9, -1.25, "监督树重启：FAILED → READY", fontsize=9, color=GREY_DARK)
    ax.text(-0.85, -1.25, "除 ACTING 外，各状态都可直接到 EXITED（图中省略）", fontsize=9, color=GREY_DARK)
    fig.savefig(OUT / "states.png")
    plt.close(fig)


# ---------------------------------------------------------------- 功能冻结检查
def fig_freeze() -> None:
    """12.10 openEuler 全量冻结检查 17 项（oe 上 /var/tmp/tianshu-freeze-1210b/summary.txt，
    docs/notes/2026-12-13-功能冻结检查.md）。"""
    items = [
        ("3、7", "生命周期与信箱\n现场实测"),
        ("3–8", "itest\nbwrap/eBPF/FC"),
        ("9", "场景一\n20/20"),
        ("9", "场景二\n原剧本"),
        ("9", "场景二\n真算"),
        ("6", "上下文\n5 条验收"),
        ("5", "L1 拒绝\n与回滚"),
        ("5", "chaos\n六种注入"),
        ("5", "L3\nmicroVM"),
        ("5", "快照池\n20 次 0 冷启"),
        ("8", "能力表\n与审计"),
        ("8", "eBPF LSM\n挡读私钥"),
        ("8", "任务树\n串联"),
        ("8", "攻防一\n越权读"),
        ("8", "攻防二\n提示注入"),
        ("6", "工具循环\nSDK/LangGraph"),
        ("9", "LangGraph\nAutoGen 适配"),
    ]
    assert len(items) == 17
    cols = 6
    fig, ax = plt.subplots(figsize=(8.4, 4.2))
    ax.set_xlim(0, cols)
    ax.set_ylim(-3.35, 0.05)
    ax.axis("off")
    for i, (_ch, name) in enumerate(items):
        r, c = divmod(i, cols)
        ax.add_patch(
            FancyBboxPatch(
                (c + 0.05, -r - 0.95),
                0.9,
                0.88,
                boxstyle="round,pad=0,rounding_size=0.06",
                fc="#EEF3FA",
                ec=PRIMARY,
                lw=1,
            )
        )
        ax.text(c + 0.5, -r - 0.24, "PASS", ha="center", fontsize=10, fontweight="bold", color=PRIMARY)
        ax.text(c + 0.5, -r - 0.62, name, ha="center", va="center", fontsize=8.2, color=TEXT, linespacing=1.15)
    ax.text(cols - 0.5, -2.62, "17/17", ha="center", va="center", fontsize=20, fontweight="bold", color=PRIMARY)
    ax.text(
        0.05, -3.25, "12.10 openEuler 24.03 全量功能冻结检查（scripts/freeze-check.sh）", fontsize=9.5, color=GREY_DARK
    )
    fig.savefig(OUT / "freeze.png")
    plt.close(fig)


# ---------------------------------------------------------------- 面板截图
def fig_panel() -> None:
    """观测面板截图（docs/notes/figs/2026-12-10-panel-running.png）裁掉下面的空白。"""
    img = plt.imread(NOTES / "figs" / "2026-12-10-panel-running.png")
    h = img.shape[0]
    crop = img[: int(h * 0.72)]
    plt.imsave(OUT / "panel.png", crop)


def main() -> None:
    setup_font()
    OUT.mkdir(parents=True, exist_ok=True)
    for f in (fig_e1, fig_routes, fig_e2, fig_e3, fig_e5, fig_e7, fig_e8, fig_states, fig_freeze, fig_panel):
        f()
        print("ok", f.__name__)


if __name__ == "__main__":
    main()
