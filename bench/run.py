"""bench/run.py：读 experiments/*.yaml，逐个跑，结果写到 results/<日期>/<实验>/（规划书 9.6 节）。

用法：python3 bench/run.py              跑全部实验
      python3 bench/run.py --exp E2     只跑一个
      python3 bench/run.py --dry-run    只列出要跑什么

每次运行都把配置、Git 提交号、内核版本、机器信息写进结果目录，文档里的每张图都能追溯到一次具体运行。
负责人：安南（各实验的具体内容由模块负责人填）。
"""

import argparse
import datetime
import json
import platform
import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent


def machine_info():
    def sh(*cmd):
        try:
            return subprocess.run(cmd, capture_output=True, text=True, check=False).stdout.strip()
        except OSError:
            return ""

    return {
        "git_commit": sh("git", "rev-parse", "HEAD"),
        "git_dirty": bool(sh("git", "status", "--porcelain")),
        "kernel": platform.release(),
        "machine": platform.machine(),
        "python": platform.python_version(),
        "cpu_count": __import__("os").cpu_count(),
        "time": datetime.datetime.now().isoformat(timespec="seconds"),
    }


def load_experiments(only=None):
    exps = []
    for f in sorted((ROOT / "experiments").glob("*.yaml")):
        spec = yaml.safe_load(f.read_text(encoding="utf-8")) or {}
        spec.setdefault("id", f.stem)
        if only and spec["id"] != only:
            continue
        exps.append(spec)
    return exps


def main(argv=None):
    ap = argparse.ArgumentParser(description="跑实验")
    ap.add_argument("--exp", help="只跑这个实验，例如 E2")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--out", default=str(ROOT / "results"))
    a = ap.parse_args(argv)

    exps = load_experiments(a.exp)
    if not exps:
        print(f"没有找到实验 {a.exp or ''}", file=sys.stderr)
        return 1
    day = datetime.date.today().isoformat()
    for e in exps:
        status = "就绪" if e.get("runner") else "未实现"
        print(f"{e['id']:4} {e.get('title', ''):12} 负责 {e.get('owner', '?'):4} {status}")
        if a.dry_run or not e.get("runner"):
            continue
        out = Path(a.out) / day / e["id"]
        out.mkdir(parents=True, exist_ok=True)
        (out / "meta.json").write_text(
            json.dumps({"experiment": e, "machine": machine_info()}, ensure_ascii=False, indent=2), encoding="utf-8"
        )
        # TODO（安南）：按 e["runner"] 调用对应场景，跑 e["grid"] 的每个配置、每个种子，结果写 runs.csv
    return 0


if __name__ == "__main__":
    sys.exit(main())
