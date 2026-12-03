"""场景一的端到端测试：模拟模型服务 + 假 tianshud（tests/fake_tianshud.py），
用 run.py 把正式任务集的每个任务各跑一遍，检查隐藏测试通过、4 个 Agent 都经历了状态变化、打回重做走通。"""

import csv
import importlib.util
import io
import json
import re
import sys
import tempfile
import threading
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
SWE = HERE.parent
ROOT = SWE.parents[1]
sys.path.insert(0, str(ROOT / "tools"))
sys.path.insert(0, str(SWE))
sys.path.insert(0, str(HERE))

import fake_tianshud  # noqa: E402
import gen_scripts  # noqa: E402
import mock_llm  # noqa: E402

# 按路径加载：bench/run.py 也叫 run，同一个 pytest 进程里可能已经导入过
_spec = importlib.util.spec_from_file_location("swe_run", SWE / "run.py")
run = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(run)

# 正式任务集：tasks/ 下除了演示格式用的 example-001 以外的全部任务
TASKS = sorted(p.name for p in (SWE / "tasks").iterdir() if p.is_dir() and p.name != "example-001")
SCRIPTS = [ROOT / "tools" / "scripts" / f"swe_{r}.json" for r in ("planner", "coder", "tester", "reviewer")]


def start(rules):
    """起模拟服务和假 tianshud，返回 (socket 路径, 假 tianshud 的状态, 日志目录, 停止函数)。"""
    llm = mock_llm.make_server(port=0, delay=False, rules=rules)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    d = Path(tempfile.mkdtemp(prefix="swe-test-"))
    (d / "logs").mkdir()
    sock = str(d / "ts.sock")
    srv, st = fake_tianshud.make_server(sock, f"http://127.0.0.1:{llm.server_address[1]}/v1", d / "logs")
    threading.Thread(target=srv.serve_forever, daemon=True).start()

    def stop():
        st.kill_all()
        for s in (srv, llm):
            s.shutdown()
            s.server_close()

    return sock, st, d, stop


@pytest.fixture
def daemon():
    _, rules = mock_llm.load_scripts(SCRIPTS)
    sock, st, d, stop = start(rules)
    yield sock, st, d
    stop()


def run_task(sock, tid, workroot):
    out = io.StringIO()
    assert (
        run.main(["--task", tid, "--sock", sock, "--header", "--timeout", "60", "--workroot", str(workroot)], out) == 0
    )
    rows = list(csv.DictReader(io.StringIO(out.getvalue())))
    assert len(rows) == 1
    return rows[0]


@pytest.mark.parametrize("tid", TASKS)
def test_task_fixed_end_to_end(daemon, tid, tmp_path):
    sock, st, _ = daemon
    row = run_task(sock, tid, tmp_path)
    assert row["success"] == "1", row
    assert row["n_agents"] == "4" and row["task"] == tid
    assert int(row["tokens_prompt"]) > 0 and int(row["tokens_output"]) > 0
    assert int(row["msg_bytes"]) > 0  # 四种交接都只带正文和句柄 ID（实验 E5）
    assert list(row)[: len(run.COLUMNS)] == run.COLUMNS

    roles = {a["role"]: a for a in st.agents.values()}
    assert set(roles) == {"planner", "coder", "tester", "reviewer"}
    for role, a in roles.items():
        seen = {to for aid, _, to, _ in st.transitions if aid == a["id"]}
        assert {"READY", "THINKING", "WAITING", "EXITED"} <= seen, (role, seen)
        assert a["exit_reason"] == "done"
    assert all(roles[r]["parent"] == roles["planner"]["id"] for r in ("coder", "tester", "reviewer"))
    assert not list(tmp_path.iterdir()), "不加 --keep 时工作目录要删掉"


def test_reject_and_redo(daemon, tmp_path):
    """humanize-002：Reviewer 打回一次，Coder 按意见再改，第二轮通过。"""
    sock, st, d = daemon
    assert run_task(sock, "humanize-002", tmp_path)["success"] == "1"
    roles = {a["role"]: a for a in st.agents.values()}
    assert roles["reviewer"]["usage"]["llm_calls"] == 2
    assert roles["coder"]["usage"]["llm_calls"] == 5  # 第一轮 3 次，第二轮 2 次
    planner_log = (d / "logs" / f"{roles['planner']['id']}-planner.log").read_text(encoding="utf-8")
    assert json.loads(planner_log.strip().splitlines()[-1])["result"].startswith("通过")


def test_tool_error_gives_up_without_crash(daemon, tmp_path):
    """Coder 取补丁时 bash 返回 503：Coder 不崩溃，报「放弃」给 Planner，大家很快收工，不会互等到超时。"""
    sock, st, d = daemon
    st.fail_tool = lambda name, args: (503, "所需的工具执行器未就绪") if args.get("cmd") == "git diff" else None
    row = run_task(sock, "humanize-001", tmp_path)
    assert float(row["makespan_s"]) < 30
    roles = {a["role"]: a for a in st.agents.values()}
    assert all(a["exit_reason"] == "done" for a in roles.values()), {r: a["exit_reason"] for r, a in roles.items()}
    planner_log = (d / "logs" / f"{roles['planner']['id']}-planner.log").read_text(encoding="utf-8")
    assert json.loads(planner_log.strip().splitlines()[-1])["result"].startswith("放弃")


def test_wrong_fix_fails_hidden_test(tmp_path):
    """剧本里没有这个任务时，模型只会说「好的」：Reviewer 一直打回，最后放弃，隐藏测试判失败。"""
    sock, st, d, stop = start(rules=[])
    try:
        row = run_task(sock, "toolz-001", tmp_path)
    finally:
        stop()
    assert row["success"] == "0" and row["n_agents"] == "4"
    planner = next(a for a in st.agents.values() if a["role"] == "planner")
    log = (d / "logs" / f"{planner['id']}-planner.log").read_text(encoding="utf-8")
    assert json.loads(log.strip().splitlines()[-1])["result"].startswith("放弃")


def test_task_set_size_and_variety():
    """第 2 周（M2）的规模：正式任务 20 个以上，六种改动类型都有，每个任务都有剧本。"""
    assert len(TASKS) >= 20
    assert set(TASKS) == set(gen_scripts.SPECS)
    types = {json.loads((SWE / "tasks" / t / "task.json").read_text(encoding="utf-8"))["bug_type"] for t in TASKS}
    assert types == {"边界条件", "比较符号", "默认参数", "异常处理", "类型转换", "其他"}


def test_scripts_up_to_date():
    assert gen_scripts.main(["--check"]) == 0


def test_issues_do_not_leak_location():
    """issue 只描述现象：不能出现文件名、模块路径。"""
    for tid in TASKS:
        task = json.loads((SWE / "tasks" / tid / "task.json").read_text(encoding="utf-8"))
        spec = gen_scripts.SPECS[tid]
        assert spec["file"] not in task["issue"]
        # 按整词查模块名：apnumber 这样的函数名里含有 number，不算泄露
        stem = re.escape(Path(spec["file"]).stem)
        assert not re.search(rf"(?<![A-Za-z_]){stem}(?![A-Za-z_])", task["issue"]), tid
        assert ".py" not in task["issue"], tid


def test_git_env_ignores_hook_variables(tmp_path, monkeypatch):
    """在 git 钩子里跑测试时 GIT_DIR 指向外面的仓库；准备工作目录不能写到那里去。"""
    outer = tmp_path / "outer.git"
    monkeypatch.setenv("GIT_DIR", str(outer))
    monkeypatch.setenv("GIT_INDEX_FILE", str(tmp_path / "outer-index"))
    task = json.loads((SWE / "tasks" / "toolz-001" / "task.json").read_text(encoding="utf-8"))
    work = tmp_path / "repo"
    run.prepare(task, work)
    assert (work / ".git").is_dir(), "快照要建在工作目录自己的 .git 里"
    assert not outer.exists() and not (tmp_path / "outer-index").exists()


def test_bytes_key_matches_agents():
    """run.py 读字节数用的黑板键要和 Agent 写的一致。按路径加载，免得和别处的 common 模块串。"""
    spec = importlib.util.spec_from_file_location("swe_common", SWE / "agents" / "common.py")
    common = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(common)
    assert common.bytes_key("a-1") == run.bytes_key("a-1")
