"""bench 框架的测试：展开运行列表、调命令收结果、失败也记一行、续跑跳过、collect 取最近一天、画图脚本能出图。

这里的实验和数字都是测试用的假数据，只验证管道，不代表任何测量结果。
"""

import csv
import sys
from pathlib import Path

import pytest
import yaml

BENCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(BENCH))
import collect  # noqa: E402
import run  # noqa: E402

# 假的实验命令：按参数输出一行 CSV（带表头）或 JSON；种子为 3 时失败，模拟一次跑挂了
FAKE = r"""
import json, sys
args = dict(zip(sys.argv[1::2], sys.argv[2::2]))
seed = int(args["--seed"])
if seed == 3:
    sys.exit("模拟失败")
if args.get("--fmt") == "json":
    print(json.dumps({"tokens_prompt": 100 * seed, "bytes": 7}))
else:
    print("exp,config,seed,tokens_prompt,tokens_cached,success,task")
    print(f"X,{args['--config']},{seed},{100 * seed},{40 * seed},1,{args['--task']}")
"""


def write_exp(tmp_path: Path, **spec) -> Path:
    d = tmp_path / "experiments"
    d.mkdir(exist_ok=True)
    fake = tmp_path / "fake.py"
    fake.write_text(FAKE, encoding="utf-8")
    base = {
        "id": "E9",
        "title": "测试",
        "owner": "安南",
        "scenario": "swe",
        "runner": {
            "cmd": [
                sys.executable,
                str(fake),
                "--config",
                "{config}",
                "--seed",
                "{seed}",
                "--task",
                "{task}",
                "--fmt",
                "{fmt}",
            ]
        },
        "grid": {"B0": {"fmt": "csv"}, "full": {"fmt": "json"}},
        "tasks": ["t1", "t2", "t3"],
        "seeds": [1, 2, 3],
    }
    base.update(spec)
    (d / f"{base['id']}.yaml").write_text(yaml.safe_dump(base, allow_unicode=True), encoding="utf-8")
    return d


def read(path: Path) -> list[dict]:
    with path.open(encoding="utf-8") as fh:
        return list(csv.DictReader(fh))


def test_plan_quick_and_repeat():
    e = {"grid": {"a": {}, "b": {"x": 1}}, "tasks": ["t1", "t2", "t3"], "seeds": [1, 2], "repeat": 2}
    items = run.plan(e)
    assert len(items) == 2 * 3 * 2 * 2
    assert [i["config"] for i in items[:12]] == ["a"] * 12  # 先跑完一个配置
    quick = run.plan(e, quick=True)
    assert {(i["task"], i["seed"]) for i in quick} == {("t1", 1), ("t2", 1)}
    assert run.plan({}) == [{"config": "default", "task": "", "seed": 0, "run": 0, "params": {}}]


def test_parse_output_formats():
    assert run.parse_output("exp,seed\nE2,1\n", ["x"]) == [{"exp": "E2", "seed": "1"}]
    assert run.parse_output("E2,7\n", ["exp", "seed"]) == [{"exp": "E2", "seed": "7"}]
    assert run.parse_output('{"a": 1}\n\n', []) == [{"a": 1}]


def test_run_records_results_and_failures(tmp_path):
    exp_dir = write_exp(tmp_path)
    out = tmp_path / "results"
    rc = run.main(["--experiments", str(exp_dir), "--out", str(out), "--date", "2026-12-14"])
    assert rc == 1  # 有失败的运行
    d = out / "2026-12-14" / "E9"
    rows = read(d / "runs.csv")
    assert len(rows) == 2 * 3 * 3
    assert list(rows[0])[: len(collect.COLUMNS)] == collect.COLUMNS
    bad = [r for r in rows if r["status"] != "ok"]
    assert {r["seed"] for r in bad} == {"3"} and all(r["success"] == "0" for r in bad)
    ok = {(r["config"], r["task"], r["seed"]): r for r in rows if r["status"] == "ok"}
    assert ok[("B0", "t2", "2")]["tokens_cached"] == "80"
    assert ok[("full", "t1", "2")]["bytes"] == "7"  # JSON 行的新列
    assert all(r["exp"] == "E9" and r["scenario"] == "swe" for r in rows)  # 命令写的 exp 以这里为准
    assert (d / "meta.json").exists() and len(list((d / "logs").glob("*.log"))) == 18
    assert "模拟失败" in (d / "logs" / "B0-t1-s3-r0.log").read_text(encoding="utf-8")


def test_resume_skips_done(tmp_path):
    exp_dir = write_exp(tmp_path, seeds=[1, 2])
    out = tmp_path / "results"
    args = ["--experiments", str(exp_dir), "--out", str(out), "--date", "d"]
    assert run.main(args) == 0
    log = out / "d" / "E9" / "logs" / "B0-t1-s1-r0.log"
    log.unlink()
    assert run.main([*args, "--resume"]) == 0
    assert not log.exists()  # 跑过的没再跑
    assert len(read(out / "d" / "E9" / "runs.csv")) == 2 * 3 * 2


def test_timeout(tmp_path):
    exp_dir = write_exp(
        tmp_path,
        runner={"cmd": [sys.executable, "-c", "import time; time.sleep(5)"], "timeout_s": 0.3},
        grid={"B0": {}},
        tasks=None,
        seeds=[1],
    )
    out = tmp_path / "r"
    assert run.main(["--experiments", str(exp_dir), "--out", str(out), "--date", "d"]) == 1
    assert read(out / "d" / "E9" / "runs.csv")[0]["status"] == "timeout"


def test_collect_latest_day(tmp_path):
    for day, seeds in (("2026-12-14", [1]), ("2026-12-15", [1, 2])):
        d = tmp_path / day / "E2"
        d.mkdir(parents=True)
        with (d / "runs.csv").open("w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=["exp", "seed", "extra"])
            w.writeheader()
            w.writerows({"exp": "E2", "seed": s, "extra": "x"} for s in seeds)
    out = tmp_path / "all.csv"
    assert collect.collect(tmp_path, out) == 2
    rows = read(out)
    assert {r["result_dir"] for r in rows} == {"2026-12-15/E2"}
    assert collect.collect(tmp_path, out, all_days=True) == 3


def test_every_experiment_has_a_plot():
    ids = {e["id"] for e in run.load_experiments()}
    plotted = {p.name.split("_")[0] for p in (BENCH / "plots").glob("E[0-9]*_*.py")}
    assert ids <= plotted


def fake_results(path: Path) -> None:
    """每个实验造几行假数据，列名照各画图脚本读的列。"""
    rows = []
    for exp, configs, extra in [
        ("E1", ["fcfs", "cp", "full"], lambda i, s: {"makespan_s": 100 - 10 * i + s, "oom": 3 - i, "n_agents": 10}),
        (
            "E2",
            ["B0", "share", "full"],
            lambda i, s: {
                "tokens_prompt": 9000 - 2000 * i,
                "tokens_cached": 1000 * i * s,
                "cost_cny": 0.01 / (i + 1),
                "success": int(s != 2),
            },
        ),
        ("E3", ["L1", "L3", "docker"], lambda i, s: {"start_latency_ms": 10 ** (i + 1) * s, "mem_mb": 20 * (i + 1)}),
        (
            "E4",
            ["B0", "full"],
            lambda i, s: {"fault_p": [0, 0.1][s % 2], "success": int(i or s % 2 == 0), "recovery_s": 1 + s},
        ),
        ("E5", ["native", "handle"], lambda i, s: {"bytes": 10 ** (5 - 2 * i), "tokens": 10 ** (4 - 2 * i)}),
        ("E6", ["B0", "full"], lambda i, s: {"block_rate": 0.2 + 0.7 * i, "false_block_rate": 0.02 * i}),
        (
            "E7",
            ["noop", "probe-off", "probe-on"],
            lambda i, s: {"latency_us": 30 + s} if i == 0 else {"makespan_s": 50 + i},
        ),
        ("E7-scene", ["probe-off", "probe-on"], lambda i, s: {"makespan_s": 50 + i + s}),
        (
            "E8",
            ["full"],
            lambda i, s: {"n_agents": [10, 50, 100][s % 3], "throughput": 5 * s, "cpu_pct": 3 * s, "rss_mb": 40 + s},
        ),
    ]:
        for i, cfg in enumerate(configs):
            for s in (1, 2, 3):
                rows.append({"exp": exp, "config": cfg, "seed": s, "status": "ok", **extra(i, s)})
    rows.append({"exp": "E2", "config": "B0", "seed": 9, "status": "error", "tokens_prompt": 10**9})
    cols = list(dict.fromkeys(k for r in rows for k in r))
    with path.open("w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=cols)
        w.writeheader()
        w.writerows(rows)


def test_plots_make_all(tmp_path, monkeypatch):
    pytest.importorskip("matplotlib")
    monkeypatch.syspath_prepend(str(BENCH / "plots"))
    import make_all
    import plotkit

    src = tmp_path / "results.csv"
    fake_results(src)
    assert all(r.get("status") == "ok" for r in plotkit.load(src, "E2"))  # 失败的运行不进图
    figs = tmp_path / "figs"
    assert make_all.main(["--csv", str(src), "--out", str(figs)]) == 0
    names = {p.stem for p in figs.glob("*.png")}
    assert names == {p.stem for p in make_all.scripts()}
    assert all((figs / f"{n}.pdf").stat().st_size > 1000 for n in names)
    # 没有数据时跳过，不算出错
    empty = tmp_path / "empty.csv"
    empty.write_text("exp,config\n", encoding="utf-8")
    assert make_all.main(["--csv", str(empty), "--out", str(tmp_path / "none")]) == 0


def test_stats_helpers(monkeypatch):
    pytest.importorskip("matplotlib")
    monkeypatch.syspath_prepend(str(BENCH / "plots"))
    import plotkit

    assert plotkit.stat([1, 2, 3, None]) == (2, 1.0, 3)
    rows = [{"seed": "1", "success": "1"}, {"seed": "1", "success": "0"}, {"seed": "2", "success": "1"}]
    mean, std, n = plotkit.rate_by_seed(rows)
    assert (mean, n) == (0.75, 2) and std > 0
    assert plotkit.sort_numeric(["100", "10", "50"]) == ["10", "50", "100"]
    assert plotkit.colors(3)[-1] == plotkit.MAIN


def test_machine_info_commit_from_env(monkeypatch):
    """不在 git 仓库里时，git_commit 取 TIANSHU_GIT_COMMIT（12.03 预跑时 rsync 到虚拟机，meta.json 里提交号是空的）。"""
    import os

    for k in [k for k in os.environ if k.startswith("GIT_")]:
        monkeypatch.delenv(k)  # 在 pre-push 钩子里跑时带着 GIT_DIR，不清掉就照样取到提交号
    monkeypatch.setattr(run, "REPO", Path("/"))
    monkeypatch.setenv("TIANSHU_GIT_COMMIT", "abc1234")
    info = run.machine_info()
    assert info["git_commit"] == "abc1234" and info["git_dirty"] is None


def test_e5_plot_without_tokens(monkeypatch):
    """tokens 列全空时（天枢这边还没填），E5 只画字节数，不报错。"""
    pytest.importorskip("matplotlib")
    monkeypatch.syspath_prepend(str(BENCH / "plots"))
    import E5_bytes
    import plotkit

    plotkit.setup()
    rows = [{"config": c, "bytes": b, "tokens": "", "status": "ok"} for c, b in (("B0", "8685"), ("tianshu", "886"))]
    fig = E5_bytes.draw(rows)
    assert len(fig.axes) == 1
