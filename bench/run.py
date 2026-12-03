"""bench/run.py：读 experiments/*.yaml，逐个跑，结果写到 results/<日期>/<实验>/（规划书 9.6 节）。

用法：python3 bench/run.py              跑全部实验
      python3 bench/run.py --exp E2     只跑一个
      python3 bench/run.py --dry-run    只列出要跑什么（每个实验多少次运行）
      python3 bench/run.py --exp E2 --quick
                                        估算花费：只跑第 1 个种子、前 2 个任务（9.6 节的提示）
      python3 bench/run.py --exp E2 --resume
                                        接着今天的结果跑，已经跑过的组合跳过

实验的 YAML 怎么写（runner 为空的实验跳过）：

    id: E2
    runner:
      cmd: [python3, scenarios/swe/run.py, --task, "{task}", --config, "{config}", --seed, "{seed}", --header]
      timeout_s: 1800          # 单次运行的上限，超时记为 status=timeout
      env: {TIANSHU_SOCK: run/tianshud.sock}
    grid:                      # 配置名 → 这个配置的参数；参数可以在 cmd、env 里用 {名字} 引用
      B0: {layout: framework}
      full: {layout: stable}
    tasks: [humanize-001, toolz-002]   # 可选；有的话每个配置、种子、任务各跑一次
    seeds: [1, 2, 3, 4, 5]
    repeat: 1                  # 同一组合重复几次，编号写进 run 列

cmd 里能用的占位符：{exp} {config} {scenario} {seed} {run} {task} {out}（这个实验的结果目录）
以及 grid 里这个配置的每个参数。命令在仓库根目录执行，标准输出里：
  - 以 { 开头的行按 JSON 读成一行结果；
  - 其余按 CSV 读：第一行以 exp, 开头就当表头，否则列名用 runner.columns（默认 collect.COLUMNS）。
exp、config、scenario、seed、run 没写的由这里补上。每次运行的标准输出和标准错误存进 logs/。

运行失败（退出码非 0、超时、没有输出结果）不丢：在 runs.csv 里记一行，status 写 error 或 timeout，
画图时排除，但 collect 汇总和文档的「诚实」一节都看得到失败次数。

每次运行都把配置、Git 提交号、内核版本、机器信息写进结果目录，文档里的每张图都能追溯到一次具体运行。
负责人：安南（各实验的具体内容由模块负责人填）。
"""

from __future__ import annotations

import argparse
import csv
import datetime
import io
import itertools
import json
import os
import platform
import subprocess
import sys
import time
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parent
sys.path.insert(0, str(ROOT))
from collect import COLUMNS  # noqa: E402

# 每行结果都有的状态列：ok、error、timeout。画图只用 ok 的行。
STATUS = "status"
KEY = ("config", "task", "seed", "run")


def _read(path: str) -> str:
    try:
        return Path(path).read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def machine_info() -> dict:
    def sh(*cmd):
        try:
            return subprocess.run(cmd, capture_output=True, text=True, check=False, cwd=REPO).stdout.strip()
        except OSError:
            return ""

    mem_kb = next((ln.split()[1] for ln in _read("/proc/meminfo").splitlines() if ln.startswith("MemTotal")), "")
    cpuinfo = _read("/proc/cpuinfo").splitlines()
    cpu = next((ln.split(":", 1)[1].strip() for ln in cpuinfo if ln.startswith("model name")), "")
    # 代码目录不带 .git 时（比如 rsync 到虚拟机）取不到提交号，就用 TIANSHU_GIT_COMMIT 传进来，图才追溯得到提交
    commit = sh("git", "rev-parse", "HEAD")
    return {
        "git_commit": commit or os.environ.get("TIANSHU_GIT_COMMIT", ""),
        "git_dirty": bool(sh("git", "status", "--porcelain")) if commit else None,
        "kernel": platform.release(),
        "os": _read("/etc/os-release").split("PRETTY_NAME=")[-1].split("\n")[0].strip('"'),
        "machine": platform.machine(),
        "cpu_model": cpu,
        "cpu_count": os.cpu_count(),
        "mem_gb": round(int(mem_kb) / 1024 / 1024, 1) if mem_kb else None,
        # 9.4 节要求实验期间 CPU 频率策略是 performance
        "cpu_governor": _read("/sys/devices/system/cpu/cpu0/cpufreq/scaling_governor") or None,
        "python": platform.python_version(),
        "hostname": platform.node(),
        "time": datetime.datetime.now().isoformat(timespec="seconds"),
    }


def load_experiments(only=None, exp_dir: Path | None = None) -> list[dict]:
    exps = []
    for f in sorted((exp_dir or ROOT / "experiments").glob("*.yaml")):
        spec = yaml.safe_load(f.read_text(encoding="utf-8")) or {}
        spec.setdefault("id", f.stem)
        if only and spec["id"] not in only:
            continue
        exps.append(spec)
    return exps


def plan(e: dict, quick: bool = False, seeds: list[int] | None = None) -> list[dict]:
    """把一个实验展开成运行列表，每项是 {config, task, seed, run, params}。顺序：配置 → 任务 → 种子 → 重复。"""
    grid = e.get("grid") or {"default": {}}
    tasks = list(e.get("tasks") or [""])
    ss = list(seeds or e.get("seeds") or [0])
    if quick:
        tasks, ss = tasks[:2], ss[:1]
    repeat = int(e.get("repeat") or 1)
    runs = []
    for config, params in grid.items():
        for task, seed, r in itertools.product(tasks, ss, range(repeat)):
            runs.append({"config": str(config), "task": task, "seed": seed, "run": r, "params": params or {}})
    return runs


def _fmt(s, vals: dict) -> str:
    return str(s).format(**vals)


def parse_output(text: str, columns: list[str]) -> list[dict]:
    """把命令的标准输出读成结果行：JSON 行，或者 CSV（带不带表头都行）。"""
    rows, csv_lines = [], []
    for ln in text.splitlines():
        if not ln.strip():
            continue
        if ln.lstrip().startswith("{"):
            rows.append(json.loads(ln))
        else:
            csv_lines.append(ln)
    if csv_lines:
        header = None if csv_lines[0].startswith("exp,") else columns
        rows.extend(csv.DictReader(io.StringIO("\n".join(csv_lines)), fieldnames=header))
    return rows


def run_one(e: dict, item: dict, out: Path, log) -> list[dict]:
    """跑一次，返回这次的结果行（失败时返回一行 status=error/timeout）。"""
    runner = e["runner"]
    vals = {
        "exp": e["id"],
        "scenario": e.get("scenario", ""),
        "out": str(out),
        **{k: v for k, v in item.items() if k != "params"},
        **item["params"],
    }
    cmd = [_fmt(a, vals) for a in runner["cmd"]]
    env = {**os.environ, **{k: _fmt(v, vals) for k, v in (runner.get("env") or {}).items()}}
    env.update(BENCH_EXP=e["id"], BENCH_CONFIG=item["config"], BENCH_SEED=str(item["seed"]), BENCH_RUN=str(item["run"]))
    name = "-".join(str(x) for x in (item["config"], item["task"], f"s{item['seed']}", f"r{item['run']}") if x != "")
    logf = out / "logs" / f"{name}.log"
    logf.parent.mkdir(exist_ok=True)
    t0 = time.monotonic()
    status, stdout, stderr = "ok", "", ""
    try:
        p = subprocess.run(
            cmd, cwd=REPO, env=env, capture_output=True, text=True, timeout=runner.get("timeout_s"), check=False
        )
        stdout, stderr = p.stdout, p.stderr
        if p.returncode != 0:
            status = "error"
    except subprocess.TimeoutExpired as ex:
        status = "timeout"
        stdout = ex.stdout.decode() if isinstance(ex.stdout, bytes) else ex.stdout or ""
        stderr = ex.stderr.decode() if isinstance(ex.stderr, bytes) else ex.stderr or ""
    except OSError as ex:
        status, stderr = "error", str(ex)
    wall = round(time.monotonic() - t0, 3)
    logf.write_text(
        f"$ {' '.join(cmd)}\n# status={status} wall_s={wall}\n--- stdout\n{stdout}\n--- stderr\n{stderr}",
        encoding="utf-8",
    )
    rows = []
    if status == "ok":
        try:
            rows = parse_output(stdout, list(runner.get("columns") or COLUMNS))
        except (ValueError, csv.Error) as ex:
            status, rows = "error", []
            print(f"    读不懂输出：{ex}", file=log)
        if not rows:
            status = "error"
    if status != "ok":
        rows = [{"success": 0}]
        print(f"    {name}：{status}，详见 {logf.relative_to(out)}", file=log)
    # 这几列以这里为准（续跑靠它们认组合）；scenario、task 命令自己写了就用命令的
    fixed = {"exp": e["id"], "config": item["config"], "seed": item["seed"], "run": item["run"], "wall_s": wall}
    soft = {"scenario": e.get("scenario", ""), "task": ""}
    if item["task"]:
        fixed["task"] = item["task"]
    out_rows = []
    for r in rows:
        r = {k: v for k, v in r.items() if k is not None and v not in (None, "")}
        out_rows.append({**soft, **r, **fixed, STATUS: r.get(STATUS) or status})
    return out_rows


def _done(path: Path) -> set[tuple]:
    if not path.exists():
        return set()
    with path.open(encoding="utf-8") as fh:
        return {tuple(str(r.get(k, "")) for k in KEY) for r in csv.DictReader(fh) if r.get(STATUS) == "ok"}


def write_rows(path: Path, rows: list[dict]) -> None:
    """追加写 runs.csv。新行出现新列时整张表重写，保证表头是全部列的并集（COLUMNS 在前）。"""
    old = []
    if path.exists():
        with path.open(encoding="utf-8") as fh:
            old = list(csv.DictReader(fh))
    allrows = old + rows
    extra = []
    for r in allrows:
        extra += [k for k in r if k not in COLUMNS and k not in extra]
    with path.open("w", newline="", encoding="utf-8") as fh:
        w = csv.DictWriter(fh, fieldnames=COLUMNS + extra)
        w.writeheader()
        w.writerows(allrows)


def run_experiment(e: dict, out: Path, quick=False, resume=False, seeds=None, log=sys.stdout) -> tuple[int, int]:
    """跑完一个实验，返回（成功次数，失败次数）。"""
    out.mkdir(parents=True, exist_ok=True)
    runs_csv = out / "runs.csv"
    if runs_csv.exists() and not resume:
        runs_csv.unlink()
    done = _done(runs_csv) if resume else set()
    meta = {"experiment": e, "machine": machine_info(), "quick": quick, "argv": sys.argv}
    (out / "meta.json").write_text(json.dumps(meta, ensure_ascii=False, indent=2, default=str), encoding="utf-8")
    if meta["machine"]["cpu_governor"] not in (None, "performance"):
        print(
            f"    注意：CPU 频率策略是 {meta['machine']['cpu_governor']}，正式实验前设成 performance（9.4 节）",
            file=log,
        )
    ok = bad = 0
    for item in plan(e, quick, seeds):
        if tuple(str(item[k]) for k in KEY) in done:
            continue
        rows = run_one(e, item, out, log)
        write_rows(runs_csv, rows)
        if all(r[STATUS] == "ok" for r in rows):
            ok += 1
        else:
            bad += 1
    return ok, bad


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="跑实验")
    ap.add_argument("--exp", action="append", help="只跑这个实验，例如 E2；可以写几次")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--quick", action="store_true", help="只跑第 1 个种子、前 2 个任务，用来估算花费")
    ap.add_argument("--resume", action="store_true", help="接着今天的结果跑，跳过已经成功的组合")
    ap.add_argument("--seeds", help="覆盖 YAML 里的种子，例如 1,2,3")
    ap.add_argument("--date", default=datetime.date.today().isoformat(), help="结果目录的日期，默认今天")
    ap.add_argument("--out", default=str(ROOT / "results"))
    ap.add_argument("--experiments", default=str(ROOT / "experiments"), help=argparse.SUPPRESS)
    a = ap.parse_args(argv)

    exps = load_experiments(a.exp, Path(a.experiments))
    if not exps:
        print(f"没有找到实验 {a.exp or ''}", file=sys.stderr)
        return 1
    seeds = [int(s) for s in a.seeds.split(",")] if a.seeds else None
    failed = 0
    for e in exps:
        n = len(plan(e, a.quick, seeds))
        status = f"就绪，{n} 次运行" if e.get("runner") else "未实现"
        print(f"{e['id']:4} {e.get('title', ''):6} 负责 {e.get('owner', '?'):4} {status}")
        if a.dry_run or not e.get("runner"):
            continue
        ok, bad = run_experiment(e, Path(a.out) / a.date / e["id"], a.quick, a.resume, seeds)
        print(f"     完成 {ok} 次，失败 {bad} 次")
        failed += bad
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
