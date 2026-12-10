"""场景二天枢版的端到端测试：模拟模型服务 + 场景一的假 tianshud（scenarios/swe/tests/fake_tianshud.py），
用 run.py 把 5 个任务各跑一遍，检查报告答全、Agent 树的形状、数据说明只作为共享段传句柄、各角色的模型调用次数。"""

import csv
import importlib.util
import io
import json
import sys
import tempfile
import threading
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
DATA = HERE.parent
ROOT = DATA.parents[1]
sys.path.insert(0, str(ROOT / "tools"))
sys.path.insert(0, str(ROOT / "scenarios" / "swe" / "tests"))

import fake_tianshud  # noqa: E402
import mock_llm  # noqa: E402


def load(name: str, path: Path):
    """按路径加载：别的场景也有 run.py、common.py，同一个 pytest 进程里可能已经导入过同名模块。"""
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


run = load("data_run", DATA / "run.py")
sys.path.insert(0, str(DATA))  # agents/common.py 要能 import roles
from roles import question_text  # noqa: E402

agents_common = load("data_agents_common", DATA / "agents" / "common.py")

TASKS = sorted(p.name for p in (DATA / "tasks").iterdir())
SCRIPTS = [ROOT / "tools" / "scripts" / f"data_{r}.json" for r in ("coordinator", "analyst", "reporter")]


def start(rules):
    llm = mock_llm.make_server(port=0, delay=False, rules=rules)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    d = Path(tempfile.mkdtemp(prefix="data-test-"))
    (d / "logs").mkdir()
    sock = str(d / "ts.sock")
    srv, st = fake_tianshud.make_server(sock, f"http://127.0.0.1:{llm.server_address[1]}/v1", d / "logs")
    threading.Thread(target=srv.serve_forever, daemon=True).start()

    def stop():
        st.kill_all()
        for s in (srv, llm):
            s.shutdown()
            s.server_close()

    return sock, st, stop


@pytest.fixture
def daemon():
    _, rules = mock_llm.load_scripts(SCRIPTS)
    sock, st, stop = start(rules)
    yield sock, st
    stop()


def run_task(sock, tid, workroot):
    out = io.StringIO()
    argv = ["--task", tid, "--sock", sock, "--header", "--timeout", "60", "--workroot", str(workroot)]
    assert run.main(argv, out) == 0
    rows = list(csv.DictReader(io.StringIO(out.getvalue())))
    assert len(rows) == 1
    return rows[0]


@pytest.mark.parametrize("tid", TASKS)
def test_task_end_to_end(daemon, tid, tmp_path):
    sock, st = daemon
    row = run_task(sock, tid, tmp_path)
    assert row["success"] == "1", row
    assert list(row)[: len(run.COLUMNS)] == run.COLUMNS and row["task"] == tid and row["scenario"] == "data"
    assert int(row["tokens_prompt"]) > 0 and int(row["tokens_output"]) > 0

    agents = list(st.agents.values())
    coord = next(a for a in agents if a["role"] == "coordinator")
    analysts = [a for a in agents if a["role"] == "analyst"]
    n = len(analysts)
    assert 3 <= n <= 5 and int(row["n_agents"]) == n + 2
    assert all(a["parent"] == coord["id"] and a["exit_reason"] == "done" for a in agents if a is not coord)
    # 每个 Analyst：一次 bash，两次模型调用（要工具、给结论）；Coordinator、Reporter 各一次，和 B0 相同
    assert all(a["usage"]["llm_calls"] == 2 and a["usage"]["tool_calls"] == 1 for a in analysts)
    for role in ("coordinator", "reporter"):
        assert next(a for a in agents if a["role"] == role)["usage"]["llm_calls"] == 1
    assert not list(tmp_path.iterdir()), "不加 --keep 时工作目录要删掉"


def test_data_description_is_one_shared_segment(daemon, tmp_path):
    """数据说明只存一份：Coordinator 和每个 Analyst 的视图映射同一个句柄（B0 里是 N+1 份拷贝）。"""
    sock, st = daemon
    assert run_task(sock, "data-001", tmp_path)["success"] == "1"
    desc = (DATA / "datasets" / "penguins.md").read_text(encoding="utf-8")
    segs = [sid for sid, s in st.segments.items() if s["content"] == desc]
    assert len(segs) == 1
    holders = [a["role"] for a in st.agents.values() if segs[0] in st.views[a["id"]]]
    assert sorted(holders) == ["analyst"] * (len(holders) - 1) + ["coordinator"]
    reporter = next(a for a in st.agents.values() if a["role"] == "reporter")
    assert segs[0] not in st.views[reporter["id"]], "Reporter 的视图里不该有数据说明（和 B0 布局一致）"


def test_view_layout_matches_b0(daemon, tmp_path):
    """视图布局和 B0 一致：Analyst 是 系统说明 → 数据说明 → 子问题；Reporter 是 系统说明 → 分析问题 → 子问题 1…N。"""
    sock, st = daemon
    assert run_task(sock, "data-003", tmp_path)["success"] == "1"
    desc = (DATA / "datasets" / "penguins.md").read_text(encoding="utf-8")
    for a in st.agents.values():
        msgs = st.messages(a["id"])
        assert msgs[0]["role"] == "system" and msgs[0]["content"].startswith(f"【角色：{a['role']}】")
        if a["role"] == "analyst":
            assert msgs[1]["content"] == desc and "【子问题：" in msgs[2]["content"]
        if a["role"] == "reporter":
            # 和 B0 一样用 roles.question_text：题面带上预设的几个方面
            task = json.loads((DATA / "tasks" / "data-003" / "task.json").read_text(encoding="utf-8"))
            assert msgs[1]["content"] == question_text(task)
            subs = [m["content"] for m in msgs[2:] if m["content"].startswith("子问题 ")]
            assert [s.split("：", 1)[0] for s in subs] == [f"子问题 {k}" for k in range(1, len(subs) + 1)]


def test_wrong_answers_fail(tmp_path):
    """剧本里没有这个任务时模型只会说「好的」：拆不出子问题，任务失败，判分为 0。"""
    sock, st, stop = start(rules=[])
    try:
        row = run_task(sock, "data-002", tmp_path)
    finally:
        stop()
    assert row["success"] == "0"


def test_keys_match_agents():
    assert run.report_key("a-1") == agents_common.report_key("a-1")
    assert run.bytes_key("a-1") == agents_common.bytes_key("a-1")


def test_msg_bytes_handles_only(daemon, tmp_path):
    """msg_bytes 只算正文和句柄：远小于数据说明的大小（B0 里每个 Analyst 都要复制一份数据说明）。"""
    sock, st = daemon
    row = run_task(sock, "data-001", tmp_path)
    desc = (DATA / "datasets" / "penguins.md").read_text(encoding="utf-8")
    n = sum(1 for a in st.agents.values() if a["role"] == "analyst")
    assert 0 < int(row["msg_bytes"]) < len(desc.encode())
    assert int(row["msg_bytes"]) < n * len(desc.encode()) / 10


def test_question_lists_every_subquestion():
    """评分按预设子问题的数字判，题面必须把每个子问题都列出来（12.10 E2 成功率口径）。"""
    for d in sorted((DATA / "tasks").iterdir()):
        task = json.loads((d / "task.json").read_text(encoding="utf-8"))
        q = question_text(task)
        assert q.startswith(f"【任务：{task['id']}】\n分析问题：{task['question']}")
        assert all(f"{k}. {sq}" in q for k, sq in enumerate(task["subquestions"], 1)), task["id"]
