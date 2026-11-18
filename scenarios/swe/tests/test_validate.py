"""validate.py 的测试：示例任务合格；改坏的任务能被查出来。"""

import json
import shutil
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import validate  # noqa: E402


def test_example_task_is_valid():
    assert validate.check_task(validate.HERE / "tasks" / "example-001") == []


def test_bug_not_caught(tmp_path, monkeypatch):
    # 把隐藏测试换成测不到 bug 的版本
    task = tmp_path / "tasks" / "weak-001"
    shutil.copytree(validate.HERE / "tasks" / "example-001", task)
    meta = json.loads((task / "task.json").read_text(encoding="utf-8"))
    meta["id"] = "weak-001"
    (task / "task.json").write_text(json.dumps(meta, ensure_ascii=False), encoding="utf-8")
    (task / "hidden_test.py").write_text("from minicalc import mean\n\ndef test_two():\n    assert mean([1, 3]) == 2\n")
    shutil.copytree(validate.HERE / "repos", tmp_path / "repos")
    monkeypatch.setattr(validate, "HERE", tmp_path)
    problems = validate.check_task(task)
    assert any("bug 没有被测到" in p for p in problems)


def test_missing_field(tmp_path):
    task = tmp_path / "t"
    task.mkdir()
    (task / "task.json").write_text("{}")
    assert "缺少字段" in validate.check_task(task)[0]
