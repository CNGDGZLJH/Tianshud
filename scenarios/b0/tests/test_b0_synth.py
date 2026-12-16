"""场景三 B0（scenarios/b0/synth.py，实验 E4 的对照组）：用模拟服务跑一份带崩溃故障的小负载。

B0（不重试）：一个节点崩溃，整个进程连同其他节点一起没了；B0+重试：从检查点接着跑，最后全部完成，
已经完成的节点不重跑，故障只注入一次。
"""

from __future__ import annotations

import csv
import dataclasses
import io
import sys
import threading
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
B0 = HERE.parent
SCEN = B0.parent
ROOT = SCEN.parent
for p in (ROOT / "tools", SCEN / "synth", SCEN):
    sys.path.insert(0, str(p))

import gen  # noqa: E402
import mock_llm  # noqa: E402
from b0 import synth as b0synth  # noqa: E402

pytest.importorskip("langgraph")


@pytest.fixture
def url():
    srv = mock_llm.make_server(port=0, delay=False)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{srv.server_address[1]}/v1"
    srv.shutdown()
    srv.server_close()


def workload(tmp_path: Path, fault_prob: float) -> tuple[Path, dict]:
    cfg = dataclasses.replace(gen.PRESETS["smoke"], fault_prob=fault_prob)  # 只有 crash
    for seed in range(1, 50):
        w = gen.generate(cfg, seed)
        if fault_prob == 0 or sum(1 for n in w["nodes"] if n["fault"]) >= 1:
            break
    p = tmp_path / "w.json"
    p.write_text(gen.dumps(w), encoding="utf-8")
    return p, w


def run(url: str, wl: Path, tmp_path: Path, retries: int) -> dict:
    out = io.StringIO()
    argv = ["--workload", str(wl), "--base-url", url, "--retries", str(retries), "--timeout", "60"]
    argv += ["--workroot", str(tmp_path / "work"), "--header"]
    assert b0synth.main(argv, out) == 0
    rows = list(csv.DictReader(io.StringIO(out.getvalue())))
    assert len(rows) == 1
    return rows[0]


def test_no_fault_all_done(url, tmp_path):
    wl, w = workload(tmp_path, 0)
    r = run(url, wl, tmp_path, 0)
    assert r["n_done"] == str(len(w["nodes"])) and r["success_rate"] == "1.000"
    assert r["attempts"] == "1" and r["collateral"] == "0" and r["blast_radius"] == "0"
    assert int(r["tokens_prompt"]) > 0


def test_crash_kills_whole_process_without_retry(url, tmp_path):
    wl, w = workload(tmp_path, 0.3)
    r = run(url, wl, tmp_path, 0)
    assert int(r["n_done"]) < len(w["nodes"])
    assert r["attempts"] == "1" and r["restarts"] == "0" and r["recovered"] == "0"


def test_retry_resumes_from_checkpoint(url, tmp_path):
    wl, w = workload(tmp_path, 0.3)
    faulted = sum(1 for n in w["nodes"] if n["fault"])
    r = run(url, wl, tmp_path, 10)
    assert r["n_done"] == str(len(w["nodes"])) and r["success_rate"] == "1.000"
    assert r["recovered"] == str(faulted)
    assert 2 <= int(r["attempts"]) <= faulted + 1  # 每个故障只注入一次，每次重试至少消掉一个
    assert r["recovery_s_mean"] != ""


def test_measure_counts_collateral_and_recovery():
    w = {
        "nodes": [
            {"id": "n0", "deps": [], "fault": {"kind": "crash", "step": 0}},
            {"id": "n1", "deps": [], "fault": None},
            {"id": "n2", "deps": ["n0"], "fault": None},
        ]
    }
    ev = [
        {"ev": "start", "node": "n0", "attempt": 0, "t": 0.0},
        {"ev": "start", "node": "n1", "attempt": 0, "t": 0.0},  # 和 n0 同时在跑，被连带杀掉
        {"ev": "resume", "attempt": 1, "t": 11.5},
        {"ev": "start", "node": "n0", "attempt": 1, "t": 11.6},
        {"ev": "done", "node": "n0", "attempt": 1, "t": 12.0},
        {"ev": "start", "node": "n1", "attempt": 1, "t": 11.6},
        {"ev": "done", "node": "n1", "attempt": 1, "t": 12.0},
    ]
    m = b0synth.measure(w, ev, [{"attempt": 0, "t": 10.0, "rc": 3}])
    assert m["collateral"] == 1 and m["recovered"] == 1 and m["recovery_s_mean"] == "1.500"
    assert m["blast_radius"] == 1 and m["blast_nodes"] == ["n2"] and m["blocked"] == 0
