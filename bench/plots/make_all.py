"""bench/plots/make_all.py：跑 plots/ 下全部 E*_*.py，有数据的出图，没数据的跳过（make bench 最后一步）。

用法：python3 bench/plots/make_all.py [--csv bench/results/results.csv] [--out bench/results/figs]
"""

import argparse
import importlib.util
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import plotkit  # noqa: E402


def scripts() -> list[Path]:
    return sorted(HERE.glob("E[0-9]*_*.py"))


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="画全部图")
    ap.add_argument("--csv", default=str(plotkit.RESULTS / "results.csv"))
    ap.add_argument("--out", default=str(plotkit.RESULTS / "figs"))
    a = ap.parse_args(argv)
    made = skipped = failed = 0
    for f in scripts():
        spec = importlib.util.spec_from_file_location(f.stem, f)
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        try:
            rc = plotkit.main(mod.EXP, mod.NAME, mod.draw, ["--csv", a.csv, "--out", a.out])
        except Exception as e:  # 一张图坏了不影响别的图
            print(f"{f.stem}：出错 {type(e).__name__}: {e}", file=sys.stderr)
            failed += 1
            continue
        made += rc == 0
        skipped += rc == 2
    print(f"出图 {made} 张，跳过 {skipped} 张（没有数据），出错 {failed} 张 → {a.out}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
