"""bench/collect.py：把 results/ 下各次运行汇总成一张 CSV，一行一次运行（规划书 9.6 节）。

画图脚本只读这张 CSV，不碰原始日志。
负责人：安南。
"""

import argparse
import csv
import sys
from pathlib import Path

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


def collect(results_dir: Path, out: Path) -> int:
    rows = []
    for f in sorted(results_dir.glob("*/*/runs.csv")):
        with f.open(encoding="utf-8") as fh:
            rows.extend(csv.DictReader(fh))
    extra = sorted({k for r in rows for k in r} - set(COLUMNS))
    with out.open("w", newline="", encoding="utf-8") as fh:
        w = csv.DictWriter(fh, fieldnames=COLUMNS + extra)
        w.writeheader()
        w.writerows(rows)
    return len(rows)


def main(argv=None):
    ap = argparse.ArgumentParser(description="汇总实验结果")
    ap.add_argument("--results", default=str(Path(__file__).resolve().parent / "results"))
    ap.add_argument("--out", default="results.csv")
    a = ap.parse_args(argv)
    n = collect(Path(a.results), Path(a.out))
    print(f"汇总了 {n} 次运行 → {a.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
