"""bench 的冒烟测试：实验定义都能读出来，dry-run 能跑通，collect 输出的列不变。"""

import csv
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import collect  # noqa: E402
import run  # noqa: E402


def test_all_experiments_defined():
    ids = [e["id"] for e in run.load_experiments()]
    # E7-scene 是 E7 的第二部分（开关 eBPF 探针的场景总时间），单独一个文件，按文件名排在 E7 前面
    assert ids == ["E1", "E2", "E3", "E4", "E5", "E6", "E7-scene", "E7", "E8"]


def test_dry_run(capsys):
    assert run.main(["--dry-run"]) == 0
    assert "E2" in capsys.readouterr().out


def test_collect(tmp_path):
    d = tmp_path / "2026-12-14" / "E2"
    d.mkdir(parents=True)
    with (d / "runs.csv").open("w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=["exp", "seed", "extra"])
        w.writeheader()
        w.writerow({"exp": "E2", "seed": 1, "extra": "x"})
    out = tmp_path / "all.csv"
    assert collect.collect(tmp_path, out) == 1
    header = out.read_text().splitlines()[0].split(",")
    assert header[: len(collect.COLUMNS)] == collect.COLUMNS and header[-2:] == ["extra", "result_dir"]
