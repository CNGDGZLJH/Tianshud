"""核对 E1/E8 矩阵与场景三运行入口的参数契约。"""

import sqlite3
import sys
from pathlib import Path

BENCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(BENCH))
import run  # noqa: E402
import synth_arm  # noqa: E402


def test_synth_experiment_commands():
    experiments = {spec["id"]: spec for spec in run.load_experiments({"E1", "E8"})}
    for exp, count in (("E1", 80), ("E8", 20)):
        spec = experiments[exp]
        items = run.plan(spec)
        assert len(items) == count
        for item in items:
            values = {**item, **item["params"]}
            cmd = [str(arg).format(**values) for arg in spec["runner"]["cmd"]]
            args = synth_arm.parse_args(cmd[2:])
            assert args.preset == exp.lower()
            assert args.n_agents == values["n_agents"]
            assert args.timeout == (600 if exp == "E1" else 300)
            assert spec["runner"]["timeout_s"] >= args.timeout + 120
            assert synth_arm.parse_args([*cmd[2:], "--timeout", "900"]).timeout == 900
    assert {item["params"]["enforcer"] for item in run.plan(experiments["E1"])} == {"noop", "sched_ext"}


def test_agent_p95_reads_normal_exits(tmp_path):
    path = tmp_path / "tianshu.db"
    db = sqlite3.connect(path)
    try:
        db.execute("CREATE TABLE transitions(seq INTEGER PRIMARY KEY, agent_id, to_s, reason, at)")
        db.executemany(
            "INSERT INTO transitions(agent_id, to_s, reason, at) VALUES (?, ?, ?, ?)",
            [
                ("a-1", "READY", "spawn", "2026-12-04T11:00:00Z"),
                ("a-2", "READY", "spawn", "2026-12-04T11:00:00Z"),
                ("a-1", "EXITED", "done", "2026-12-04T11:00:00.100Z"),
                ("a-2", "EXITED", "done", "2026-12-04T11:00:00.250Z"),
            ],
        )
        db.commit()
    finally:
        db.close()
    assert synth_arm.agent_p95(path, 2) == 250
