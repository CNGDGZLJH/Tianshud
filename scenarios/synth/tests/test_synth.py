"""场景三的测试：生成器可复现、形状和比例可控；用模拟服务 + 假 tianshud 端到端跑一份小负载。"""

from __future__ import annotations

import csv
import dataclasses
import importlib.util
import io
import json
import sys
import tempfile
import threading
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
SYNTH = HERE.parent
ROOT = SYNTH.parents[1]
sys.path.insert(0, str(ROOT / "tools"))
sys.path.insert(0, str(ROOT / "scenarios" / "swe" / "tests"))
sys.path.insert(0, str(SYNTH))

import agent  # noqa: E402
import fake_tianshud  # noqa: E402
import gen  # noqa: E402
import mock_llm  # noqa: E402

# 按路径加载：bench/run.py、scenarios/swe/run.py 也叫 run
_spec = importlib.util.spec_from_file_location("synth_run", SYNTH / "run.py")
run = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(run)

SMOKE = gen.PRESETS["smoke"]


def test_same_seed_same_bytes():
    c = gen.PRESETS["default"]
    assert gen.dumps(gen.generate(c, 7)) == gen.dumps(gen.generate(c, 7))
    assert gen.dumps(gen.generate(c, 7)) != gen.dumps(gen.generate(c, 8))


@pytest.mark.parametrize("n,layers,fanout", [(10, 3, 2.0), (50, 5, 1.0), (200, 6, 1.5), (3, 5, 2.0)])
def test_shape(n, layers, fanout):
    c = dataclasses.replace(gen.PRESETS["default"], n_agents=n, layers=layers, fanout=fanout)
    w = gen.generate(c, 1)
    nodes = w["nodes"]
    assert len(nodes) == n and len({x["id"] for x in nodes}) == n
    layer = {x["id"]: x["layer"] for x in nodes}
    for x in nodes:
        assert all(layer[d] == x["layer"] - 1 for d in x["deps"]), "只依赖上一层"
        assert bool(x["deps"]) == (x["layer"] > 0), "第 0 层没有依赖，其余层至少一个"
    widths = gen.stats(w)["widths"]
    assert len(widths) == min(n, layers) and min(widths) >= 1
    if fanout > 1 and n >= 10:
        assert widths[-1] > widths[0], "扇出大于 1 时越往下越宽"


def test_fault_probability():
    assert gen.stats(gen.generate(dataclasses.replace(SMOKE, fault_prob=0.0), 1))["faults"] == 0
    assert gen.stats(gen.generate(dataclasses.replace(SMOKE, fault_prob=1.0), 1))["faults"] == SMOKE.n_agents


def test_text_length_matches_mock_tokens():
    for n in (1, 7, 128, 1500):
        assert mock_llm.ntok(agent.text("k", n)) == n
    assert agent.text("k", 50) == agent.text("k", 50) != agent.text("j", 50)


def test_shared_prefix_ratio():
    c = dataclasses.replace(SMOKE, prefix_tokens=400, shared_ratio=0.75)
    w = gen.generate(c, 3)
    a, b = w["nodes"][0], w["nodes"][1]
    sa, oa = agent.prefix_texts(w, a)
    sb, ob = agent.prefix_texts(w, b)
    assert sa == sb and oa != ob
    assert mock_llm.ntok(sa) == 300 and mock_llm.ntok(oa) == 100


def test_cli_stats(capsys):
    assert gen.main(["--preset", "e8", "--n-agents", "50", "--seed", "2", "--stats"]) == 0
    s = json.loads(capsys.readouterr().out)
    assert s["n_agents"] == 50 and s["critical_path_s"] <= s["serial_s"]


@pytest.fixture
def daemon():
    llm = mock_llm.make_server(port=0, delay=False)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    d = Path(tempfile.mkdtemp(prefix="synth-test-"))
    (d / "logs").mkdir()
    sock = str(d / "ts.sock")
    srv, st = fake_tianshud.make_server(sock, f"http://127.0.0.1:{llm.server_address[1]}/v1", d / "logs")
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield sock, st
    srv.shutdown()
    st.kill_all()
    llm.shutdown()


def run_once(sock, tmp_path, *extra) -> dict:
    out = io.StringIO()
    argv = ["--preset", "smoke", "--seed", "5", "--sock", sock, "--workroot", str(tmp_path), "--header", *extra]
    assert run.main(argv, out=out) == 0
    return next(csv.DictReader(io.StringIO(out.getvalue())))


def test_end_to_end_respects_deps(daemon, tmp_path):
    sock, st = daemon
    row = run_once(sock, tmp_path)
    assert row["success"] == "1" and row["n_agents"] == "10" and row["n_done"] == "10"
    assert int(row["tokens_cached"]) > 0, "共用的系统前缀应当命中模拟服务的前缀缓存"
    assert int(row["tokens_output"]) > 0
    # 每个 Agent 都在它依赖的任务的 Agent 退出以后才创建
    w = gen.generate(SMOKE, 5)
    by_task = {a["task_id"]: a for a in st.agents.values()}
    first = {}
    for i, (aid, _, to, _) in enumerate(st.transitions):
        first.setdefault((aid, to), i)
    prefix = next(iter(by_task)).rsplit("-", 1)[0]
    for n in w["nodes"]:
        me = by_task[f"{prefix}-{n['id']}"]
        for d in n["deps"]:
            dep = by_task[f"{prefix}-{d}"]
            assert first[(dep["id"], "EXITED")] < first[(me["id"], "READY")]


def test_e1_records_queue_and_step_timings(daemon, tmp_path, monkeypatch):
    sock, _ = daemon
    timings = tmp_path / "timings"
    timings.mkdir()
    monkeypatch.setenv("TIANSHU_E1_TIMING_DIR", str(timings))
    assert run_once(sock, tmp_path)["n_done"] == "10"
    traces = list(timings.glob("*.json"))
    assert len(traces) == 10
    expected = {node["id"]: len(node["steps"]) for node in gen.generate(SMOKE, 5)["nodes"]}
    actual = {}
    for path in traces:
        trace = json.loads(path.read_text(encoding="utf-8"))
        actual[trace["node"]] = len(trace["steps"])
        assert int(path.with_suffix(".submit_to_start").read_text(encoding="utf-8")) >= 0
        assert all(step["llm_ms"] >= 0 and step["tool_ms"] >= 0 for step in trace["steps"])
    assert actual == expected


def test_reproducible_tokens(daemon, tmp_path):
    """同一个种子跑两遍，发给模型的 token 数一样（命中数受第一遍的缓存影响，不比）。"""
    sock, _ = daemon
    a, b = run_once(sock, tmp_path), run_once(sock, tmp_path)
    assert a["workload"] == b["workload"]
    assert (a["tokens_prompt"], a["tokens_output"]) == (b["tokens_prompt"], b["tokens_output"])


def test_crash_blocks_descendants(daemon, tmp_path):
    sock, _ = daemon
    row = run_once(sock, tmp_path, "--fault-prob", "1.0")
    assert row["success"] == "0"
    # 每个节点都带崩溃故障：第 0 层全部失败，后面的层全部受阻
    roots = gen.stats(gen.generate(SMOKE, 5))["widths"][0]
    assert (int(row["n_failed"]), int(row["n_blocked"]), row["n_done"]) == (roots, SMOKE.n_agents - roots, "0")


def test_hang_counts_as_timeout(daemon, tmp_path):
    """第 0 层全部挂住：超时后它们记作超时，下游全部受阻，不能算成 0 失败 0 受阻。"""
    sock, _ = daemon
    row = run_once(
        sock, tmp_path, "--fault-prob", "1.0", "--fault-mix", '{"hang": 1}', "--hang-s", "30", "--timeout", "2"
    )
    roots = gen.stats(gen.generate(SMOKE, 5))["widths"][0]
    assert row["success"] == "0" and row["n_done"] == "0"
    assert (int(row["n_timeout"]), int(row["n_blocked"])) == (roots, SMOKE.n_agents - roots)


def test_fault_fires_only_on_first_runs(tmp_path):
    """重启后沿用工作目录：默认只有第一次运行注入，fault_repeat=0 时每次都注入。"""
    assert agent.fault_due("n1", {}, tmp_path)
    assert not agent.fault_due("n1", {}, tmp_path)
    assert agent.fault_due("n2", {"fault_repeat": 2}, tmp_path)
    assert agent.fault_due("n2", {"fault_repeat": 2}, tmp_path)
    assert not agent.fault_due("n2", {"fault_repeat": 2}, tmp_path)
    assert all(agent.fault_due("n3", {"fault_repeat": 0}, tmp_path) for _ in range(5))


def test_fault_mark_survives_crash_mid_write(tmp_path, monkeypatch):
    """B0 里别的节点 os._exit 时这里可能写到一半：计数文件不能被留成空的（12-17，B0 重试测试偶发失败的根因）。"""
    assert agent.fault_due("n1", {"fault_repeat": 2}, tmp_path)

    def torn(self, data, *a, **kw):  # 模拟写到一半进程没了：文件已截断，内容没写进去
        open(self, "w").close()
        raise SystemExit(1)

    monkeypatch.setattr(Path, "write_text", torn)
    with pytest.raises(SystemExit):
        agent.fault_due("n1", {"fault_repeat": 2}, tmp_path)
    monkeypatch.undo()
    assert (tmp_path / ".synth-fault-n1").read_text() == "1"
    assert agent.fault_due("n1", {"fault_repeat": 2}, tmp_path)  # 那次没注入成，这次照样注入
    assert not agent.fault_due("n1", {"fault_repeat": 2}, tmp_path)
