"""bench/collect.py：把 results/ 下各次运行汇总成一张 CSV，一行一次运行（规划书 9.6 节）。

画图脚本只读这张 CSV，不碰原始日志。
同一个实验跑过好几天时，默认只取最近那天的结果（文档里的图要能追溯到一次具体运行）；
要全部带上就加 --all-days。每行末尾的 result_dir 写着它来自哪个结果目录。
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import sys
from pathlib import Path

RESULTS = Path(__file__).resolve().parent / "results"

# CSV 的列，三个人的实验都按这个格式输出；要加列在末尾加，不改已有的列名。
COLUMNS = [
    "exp",
    "config",
    "scenario",
    "seed",
    "run",
    "makespan_s",
    "tokens_prompt",
    "tokens_cached",
    "tokens_output",
    "cost_cny",
    "success",
    "oom",
    "restarts",
    "p95_latency_ms",
]


def pick_dirs(results_dir: Path, all_days: bool = False) -> list[Path]:
    """results/<日期>/<实验>/runs.csv：默认每个实验只取日期最大的那个目录。"""
    found = sorted(f.parent for f in results_dir.glob("*/*/runs.csv"))
    if all_days:
        return found
    latest: dict[str, Path] = {}
    for d in found:  # 按日期升序，后面的覆盖前面的
        latest[d.name] = d
    return sorted(latest.values(), key=lambda d: d.name)


def collect(results_dir: Path, out: Path, all_days: bool = False) -> int:
    rows = []
    for d in pick_dirs(results_dir, all_days):
        with (d / "runs.csv").open(encoding="utf-8") as fh:
            for r in csv.DictReader(fh):
                r["result_dir"] = f"{d.parent.name}/{d.name}"
                rows.append(r)
    extra = []
    for r in rows:
        extra += [k for k in r if k not in COLUMNS and k not in extra and k != "result_dir"]
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open("w", newline="", encoding="utf-8") as fh:
        w = csv.DictWriter(fh, fieldnames=COLUMNS + extra + ["result_dir"])
        w.writeheader()
        w.writerows(rows)
    return len(rows)


def main(argv=None):
    ap = argparse.ArgumentParser(description="汇总实验结果")
    ap.add_argument("--results", default=str(RESULTS))
    ap.add_argument("--out", default=str(RESULTS / "results.csv"))
    ap.add_argument("--all-days", action="store_true", help="同一实验的每一天都带上（默认只取最近一天）")
    a = ap.parse_args(argv)
    n = collect(Path(a.results), Path(a.out), a.all_days)
    print(f"汇总了 {n} 行 → {a.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
