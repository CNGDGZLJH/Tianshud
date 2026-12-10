import json
import sqlite3
import sys
from contextlib import closing
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from e1_timing import collect_timings  # noqa: E402


def test_collect_timings_keeps_units_and_rejects_missing_samples(tmp_path):
    db_path = tmp_path / "test.db"
    with closing(sqlite3.connect(db_path)) as db, db:
        db.execute("CREATE TABLE tasks(json TEXT)")
        db.execute(
            "INSERT INTO tasks VALUES (?)",
            (json.dumps(dict(id="synth-n1", state="DONE", agent_id="a-1")),),
        )
    with pytest.raises(ValueError, match="缺少提交到启动样本"):
        collect_timings(db_path, tmp_path, 1)
    (tmp_path / "a-1.submit_to_start").write_text("500000000")
    (tmp_path / "a-1.json").write_text(json.dumps(dict(node="n1", steps=[dict(llm_ms=25, tool_ms=10)])))
    result = collect_timings(db_path, tmp_path, 1)
    assert result["submit_to_start_median_ms"] == 500
    assert result["llm_p95_ms"] == 25
    assert result["tool_sum_ms"] == 10
    assert result["timed_tasks"] == 1
