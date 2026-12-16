"""bench/ch5_report.py：第 5 章补测的汇总表和图（检查点耗时、开着 chaos llm 时的网关重试与熔断）。

    .venv/bin/python bench/ch5_report.py --gw <ch5_gateway.py 的 --out> --ckpt <ckpt-*.csv 所在目录> \
        --out docs/notes/w4-data

输出 ch5-gateway-calls.csv（每次调用）、ch5-gateway.csv（按配置和错误率汇总）、ch5-ckpt.csv（每次测量）、
ch5-ckpt-summary.csv（中位数）、两张图 ch5_gateway_timeline、ch5_ckpt（PDF、PNG），并打印 Markdown 表。
"""

import argparse
import csv
import json
import statistics
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent / "plots"))
import plotkit as pk  # noqa: E402


def pct(v, q):
    v = sorted(v)
    if not v:
        return float("nan")
    k = (len(v) - 1) * q
    lo, hi = int(k), min(int(k) + 1, len(v) - 1)
    return v[lo] + (v[hi] - v[lo]) * (k - lo)


def gateway(src: Path, out: Path):
    rows = [json.loads(x) for x in (src / "calls.jsonl").read_text().splitlines()]
    cols = [
        "exp",
        "cfg",
        "rate",
        "seed",
        "i",
        "t",
        "latency_ms",
        "ok",
        "status",
        "err_class",
        "primary_req",
        "primary_503",
        "fallback_req",
    ]
    with open(out / "ch5-gateway-calls.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for r in rows:
            w.writerow(r)
    summ = []
    steady = [r for r in rows if r["exp"] == "steady"]
    for cfg in ["direct", "tianshu", "fallback"]:
        for rate in sorted({r["rate"] for r in steady}):
            g = [r for r in steady if r["cfg"] == cfg and r["rate"] == rate]
            if not g:
                continue
            seeds = sorted({r["seed"] for r in g})
            per_seed = [sum(r["ok"] for r in g if r["seed"] == s) / sum(1 for r in g if r["seed"] == s) for s in seeds]
            lat = [r["latency_ms"] for r in g if "latency_ms" in r]
            prim = [r for r in g if r.get("primary_req", 0) > 0]
            summ.append(
                {
                    "cfg": cfg,
                    "rate": rate,
                    "seeds": len(seeds),
                    "calls": len(g),
                    "success_mean": round(statistics.mean(per_seed), 4),
                    "success_sd": round(statistics.stdev(per_seed), 4) if len(per_seed) > 1 else 0.0,
                    "primary_req": sum(r.get("primary_req", 0) for r in g),
                    "retries": sum(r["primary_req"] - 1 for r in prim),
                    "exhausted": sum(1 for r in g if r.get("primary_req") == 4 and r.get("primary_503") == 4),
                    "circuit_open_calls": sum(1 for r in g if cfg != "direct" and r.get("primary_req", 1) == 0),
                    "diverted": sum(1 for r in g if r.get("fallback_req", 0) > 0),
                    "lat_p50_ms": round(pct(lat, 0.5), 1) if lat else "",
                    "lat_p95_ms": round(pct(lat, 0.95), 1) if lat else "",
                    "lat_max_ms": round(max(lat), 1) if lat else "",
                }
            )
    with open(out / "ch5-gateway.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(summ[0]))
        w.writeheader()
        w.writerows(summ)
    print(
        "| 配置 | 错误率 | 调用数 | Agent 看到的成功率 | 主后端请求 | 重试 | 重试用尽（熔断） "
        "| 熔断期间直接失败 | 转备用 | 延迟 p50 / p95 / 最大（ms） |"
    )
    print("|---|---|---|---|---|---|---|---|---|---|")
    for s in summ:
        lat = "—" if s["lat_p50_ms"] == "" else f'{s["lat_p50_ms"]} / {s["lat_p95_ms"]} / {s["lat_max_ms"]}'
        print(
            f'| {s["cfg"]} | {s["rate"]:.0%} | {s["calls"]} | {s["success_mean"]:.1%} ± {s["success_sd"]:.1%} | '
            f'{s["primary_req"]} | {s["retries"]} | {s["exhausted"]} | {s["circuit_open_calls"]} | '
            f'{s["diverted"]} | {lat} |'
        )

    tl = [r for r in rows if r["exp"] == "timeline"]
    if not tl:
        return
    pk.setup()
    fig, axes = pk.figure(ncols=2, width=6.8)
    kinds = [
        ("主后端成功", lambda r: r["ok"] and r["fallback_req"] == 0, pk.MAIN, "o"),
        ("经备用后端成功", lambda r: r["ok"] and r["fallback_req"] > 0, pk.MAIN_LIGHT, "s"),
        ("重试用尽后失败", lambda r: not r["ok"] and r["primary_req"] > 0, pk.INK, "X"),
        ("熔断中直接失败", lambda r: not r["ok"] and r["primary_req"] == 0, pk.GRAYS[1], "x"),
    ]
    for ax, cfg, title in zip(axes, ["tianshu", "fallback"], ["只有主后端", "主后端配了备用后端"], strict=True):
        g = [r for r in tl if r["cfg"] == cfg]
        ax.axvspan(20, 60, color="#f3f4f6", zorder=0)
        for label, pred, color, m in kinds:
            pts = [r for r in g if pred(r)]
            if pts:
                ax.scatter(
                    [r["t"] for r in pts],
                    [max(r["latency_ms"], 1) / 1000 for r in pts],
                    s=12,
                    color=color,
                    marker=m,
                    label=label,
                    zorder=3,
                    linewidths=0.8,
                )
        ax.set_yscale("log")
        ax.set_xlabel(f"时间（秒）  {title}")
        ax.set_xlim(0, max(r["t"] for r in g) + 2)
        ax.text(40, 6, "主后端全部 503", ha="center", fontsize=7, color=pk.GRAYS[0])
        ax.set_ylim(0.001, 10)
    axes[0].set_ylabel("调用耗时（秒）")
    h, lab = [], []
    for ax in axes:
        for hh, ll in zip(*ax.get_legend_handles_labels(), strict=True):
            if ll not in lab:
                h.append(hh)
                lab.append(ll)
    fig.legend(h, lab, loc="upper center", ncol=4, bbox_to_anchor=(0.5, 1.08), fontsize=7)
    pk.save(fig, out, "ch5_gateway_timeline")
    for cfg in ["tianshu", "fallback"]:
        g = [r for r in tl if r["cfg"] == cfg]
        print(f"\n时间线 {cfg}：")
        prev = None
        for r in g:
            k = "ok" if r["ok"] and r["fallback_req"] == 0 else "fb" if r["ok"] else r["err_class"]
            if k != prev or r["latency_ms"] > 300:
                print(
                    f'  t={r["t"]:6.1f}s {k:16s} {r["latency_ms"]:8.1f} ms 主{r["primary_req"]} 备{r["fallback_req"]}'
                )
            prev = k


def ckpt(src: Path, out: Path):
    rows = []
    for p in sorted(src.glob("ckpt-*.csv")):
        tag = p.stem.split("-", 1)[1]
        for r in csv.DictReader(open(p)):
            r["fs"] = f'{tag}({r["fs"]})'
            rows.append(r)
    if not rows:
        return
    with open(out / "ch5-ckpt.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0]))
        w.writeheader()
        w.writerows(rows)
    stages = ["checkpoint", "judge", "restore", "bash_plain", "bash_snapshot"]
    summ = []
    for fs in dict.fromkeys(r["fs"] for r in rows):
        for wl in dict.fromkeys(r["workload"] for r in rows):
            g = [r for r in rows if r["fs"] == fs and r["workload"] == wl]
            if not g:
                continue
            s = {"fs": fs, "workload": wl, "files": int(g[0]["files"]), "mib": round(int(g[0]["bytes"]) / 2**20, 2)}
            for st in stages:
                v = [float(r["ms"]) for r in g if r["stage"] == st]
                s[st + "_p50"] = round(pct(v, 0.5), 2) if v else ""
                s[st + "_p90"] = round(pct(v, 0.9), 2) if v else ""
            summ.append(s)
    with open(out / "ch5-ckpt-summary.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(summ[0]))
        w.writeheader()
        w.writerows(summ)
    print(
        "\n| 文件系统 | 工作目录 | 文件数 | 大小（MiB） | 打检查点 | 破坏性判定 | 回滚 "
        "| bash 不带检查点 | bash 带检查点 |"
    )
    print("|---|---|---|---|---|---|---|---|---|")
    for s in summ:

        def cell(st, s=s):
            return f'{s[st + "_p50"]}（{s[st + "_p90"]}）' if s[st + "_p50"] != "" else "—"

        print(
            f'| {s["fs"]} | {s["workload"]} | {s["files"]} | {s["mib"]} | {cell("checkpoint")} | {cell("judge")} | '
            f'{cell("restore")} | {cell("bash_plain")} | {cell("bash_snapshot")} |'
        )

    pk.setup()
    fig, axes = pk.figure(ncols=2, width=6.8)
    disk = [s for s in summ if s["fs"].startswith("disk")]
    disk.sort(key=lambda s: s["mib"])
    for ax, keys in zip(
        axes,
        [
            [
                ("checkpoint", "打检查点", pk.MAIN, "o"),
                ("restore", "回滚", pk.GRAYS[0], "s"),
                ("judge", "破坏性判定", pk.GRAYS[1], "^"),
            ],
            [("bash_snapshot", "bash 带检查点", pk.MAIN, "o"), ("bash_plain", "bash 不带检查点", pk.GRAYS[0], "s")],
        ],
        strict=True,
    ):
        for st, label, color, m in keys:
            pts = [(s["mib"], s[st + "_p50"]) for s in disk if s[st + "_p50"] != ""]
            if pts:
                ax.plot([p[0] for p in pts], [p[1] for p in pts], marker=m, color=color, label=label, lw=1.2, ms=4)
        ax.set_xscale("log")
        ax.set_yscale("log")
        ax.set_xlabel("工作目录大小（MiB）")
        ax.legend(fontsize=7)
    axes[0].set_ylabel("耗时中位数（ms）")
    pk.save(fig, out, "ch5_ckpt")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--gw", type=Path)
    ap.add_argument("--ckpt", type=Path)
    ap.add_argument("--out", type=Path, required=True)
    a = ap.parse_args()
    a.out.mkdir(parents=True, exist_ok=True)
    if a.gw:
        gateway(a.gw, a.out)
    if a.ckpt:
        ckpt(a.ckpt, a.out)


if __name__ == "__main__":
    main()
