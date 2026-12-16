"""B0 对照组的测试：用模拟服务把场景一、场景二从头跑到尾，并检查和天枢版「同样的提示词、同样的工具」。"""

import argparse
import csv
import io
import json
import re
import sys
import threading
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
B0 = HERE.parent
SCEN = B0.parent
ROOT = SCEN.parent
sys.path.insert(0, str(ROOT / "tools"))
sys.path.insert(0, str(SCEN))

import mock_llm  # noqa: E402
from b0 import data as b0data  # noqa: E402
from b0 import swe as b0swe  # noqa: E402
from b0.agent import Agent  # noqa: E402
from b0.hosttools import ToolError, run_tool  # noqa: E402
from b0.llm import LLM, Backend, Usage, drop_think, parse_tool_call, tool_defs, tool_prompt  # noqa: E402

SWE_TASKS = ["humanize-001", "humanize-002", "humanize-003", "toolz-001", "toolz-002"]
DATA_TASKS = sorted(p.name for p in (SCEN / "data" / "tasks").iterdir())


def mock(scripts):
    _, rules = mock_llm.load_scripts(scripts)
    srv = mock_llm.make_server(port=0, delay=False, rules=rules)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, f"http://127.0.0.1:{srv.server_address[1]}/v1"


@pytest.fixture
def swe_mock():
    srv, url = mock([ROOT / "tools" / "scripts" / f"swe_{r}.json" for r in ("planner", "coder", "tester", "reviewer")])
    yield url
    srv.shutdown()
    srv.server_close()


@pytest.fixture
def data_mock():
    srv, url = mock([ROOT / "tools" / "scripts" / f"data_{r}.json" for r in ("coordinator", "analyst", "reporter")])
    yield url
    srv.shutdown()
    srv.server_close()


def run_main(mod, argv):
    out = io.StringIO()
    assert mod.main(argv, out) == 0
    rows = list(csv.DictReader(io.StringIO(out.getvalue())))
    assert len(rows) == 1
    return rows[0]


@pytest.mark.parametrize("tid", SWE_TASKS)
def test_swe_end_to_end(swe_mock, tid, tmp_path):
    row = run_main(
        b0swe, ["--task", tid, "--backend", "mock", "--base-url", swe_mock, "--header", "--workroot", str(tmp_path)]
    )
    assert row["success"] == "1", row
    assert row["config"] == "B0" and row["scenario"] == "swe" and row["n_agents"] == "4"
    assert int(row["tokens_prompt"]) > 0 and int(row["tokens_output"]) > 0 and int(row["msg_bytes"]) > 0
    assert list(row)[: len(b0swe.COLUMNS)] == b0swe.COLUMNS
    assert not list(tmp_path.iterdir()), "不加 --keep 时工作目录要删掉"


def test_swe_reject_and_redo(swe_mock, tmp_path):
    """humanize-002：Reviewer 打回一次，Coder 再改一轮；调用次数和天枢版的测试（test_reject_and_redo）一样。"""
    usage = Usage()
    args = b0swe.parse(["--task", "humanize-002", "--base-url", swe_mock, "--workroot", str(tmp_path)])
    row = b0swe.run(args, usage)
    assert row["success"] == 1
    calls = {aid.split("-")[0]: a["calls"] for aid, a in usage.per_agent.items()}
    assert calls["reviewer"] == 2 and calls["coder"] == 5


def test_swe_wrong_fix_fails(tmp_path):
    """剧本里没有这个任务：模型只说「好的」，Reviewer 一直打回直到放弃，隐藏测试判失败。"""
    srv, url = mock([])
    try:
        usage = Usage()
        row = b0swe.run(b0swe.parse(["--task", "toolz-001", "--base-url", url, "--workroot", str(tmp_path)]), usage)
    finally:
        srv.shutdown()
        srv.server_close()
    assert row["success"] == 0
    calls = {aid.split("-")[0]: a["calls"] for aid, a in usage.per_agent.items()}
    assert calls["reviewer"] == b0swe.MAX_ROUNDS + 1


@pytest.mark.parametrize("tid", DATA_TASKS)
def test_data_end_to_end(data_mock, tid, tmp_path):
    row = run_main(
        b0data,
        ["--task", tid, "--base-url", data_mock, "--header", "--workroot", str(tmp_path), "--max-concurrency", "3"],
    )
    task = json.loads((SCEN / "data" / "tasks" / tid / "task.json").read_text(encoding="utf-8"))
    assert row["success"] == "1", row
    assert row["scenario"] == "data" and int(row["n_agents"]) == len(task["subquestions"]) + 2
    # 数据说明给每个 Analyst 各复制一份
    desc = (SCEN / "data" / "datasets" / "penguins.md").read_text(encoding="utf-8")
    assert int(row["msg_bytes"]) > len(task["subquestions"]) * len(desc.encode())


def test_data_wrong_answers_fail(tmp_path):
    """模型只会说「好的」：拆出来的不是问题，报告里没有数字，判失败而不是崩溃。"""
    srv, url = mock([])
    try:
        row = b0data.run(b0data.parse(["--task", DATA_TASKS[0], "--base-url", url, "--workroot", str(tmp_path)]))
    finally:
        srv.shutdown()
        srv.server_close()
    assert row["success"] == 0


# ---- 和天枢版一致性的检查（9.2 节：同样的提示词、同样的工具）----


def go_tool_prompt_literals() -> list[str]:
    src = (ROOT / "internal" / "gateway" / "reply.go").read_text(encoding="utf-8")
    body = src[src.index("func ToolPrompt") :]
    body = body[: body.index("\n}\n")]
    return [s.replace('\\"', '"') for s in re.findall(r'"((?:[^"\\]|\\.)*)"', body) if s]


def test_tool_prompt_matches_gateway():
    p = tool_prompt(["read_file", "bash"])
    lits = go_tool_prompt_literals()
    assert lits and all(x in p for x in lits if x != "、"), lits
    assert "read_file、bash" in p
    assert tool_prompt([]) == ""


def test_tool_defs_match_gateway():
    src = (ROOT / "internal" / "gateway" / "reply.go").read_text(encoding="utf-8")
    d = tool_defs(["grep"])[0]
    assert d["type"] == "function" and d["function"]["parameters"]["required"] == ["pattern"]
    assert tool_defs(["bash"])[0]["function"]["parameters"]["properties"].keys() == {"cmd"}
    assert tool_defs(["自定义"])[0]["function"]["parameters"] == {"type": "object"}
    assert "//go:embed tool_schemas.json" in src
    assert (
        '"天枢工具 " + name + "，参数见工具说明"' in src
        and d["function"]["description"] == "天枢工具 grep，参数见工具说明"
    )


@pytest.mark.parametrize(
    ("text", "want"),
    [
        ('{"tool": "read_file", "args": {"path": "a.py"}}', {"name": "read_file", "args": {"path": "a.py"}}),
        ('```json\n{"tool": "bash", "args": {"cmd": "ls"}}\n```', {"name": "bash", "args": {"cmd": "ls"}}),
        ('{"tool": "bash"}', {"name": "bash", "args": {}}),
        ('{"tool": ""}', None),
        ("好的，任务完成。", None),
        ('{"name": "x"}', None),
    ],
)
def test_parse_tool_call_like_gateway(text, want):
    assert parse_tool_call(text) == want


def test_swe_prompts_are_the_tianshu_ones():
    sys.path.insert(0, str(SCEN / "swe" / "agents"))
    import common

    assert b0swe.ROLE_PROMPTS is common.ROLE_PROMPTS and b0swe.ROLE_TOOLS is common.ROLE_TOOLS


def test_native_tool_call_history(tmp_path):
    """后端返回原生 tool_calls 时，历史里记成和 Go 的 json.Marshal 一样的文本。"""
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    class H(BaseHTTPRequestHandler):
        def do_POST(self):  # noqa: N802
            self.rfile.read(int(self.headers["Content-Length"]))
            msg = {"role": "assistant", "content": None}
            msg["tool_calls"] = [{"type": "function", "function": {"name": "read_file", "arguments": '{"path":"x"}'}}]
            data = json.dumps({"choices": [{"message": msg}], "usage": {"prompt_tokens": 3}}).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *a):
            pass

    srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        llm = LLM(Backend("t", f"http://127.0.0.1:{srv.server_address[1]}/v1", "m"))
        r = llm.chat("a", [{"role": "user", "content": "hi"}], ["read_file"])
    finally:
        srv.shutdown()
        srv.server_close()
    assert r.tool_call == {"name": "read_file", "args": {"path": "x"}}
    assert r.history == '{"args":{"path":"x"},"tool":"read_file"}'


# ---- 宿主机工具 ----


def test_host_tools(tmp_path):
    (tmp_path / "pkg").mkdir()
    (tmp_path / "pkg" / "a.py").write_text("x = 1\ny = 2\n", encoding="utf-8")
    allowed = ["read_file", "list_dir", "grep", "bash"]
    assert run_tool(tmp_path, "read_file", {"path": "pkg/a.py"}, allowed) == "x = 1\ny = 2\n"
    assert run_tool(tmp_path, "list_dir", {}, allowed) == "pkg/"
    assert run_tool(tmp_path, "grep", {"pattern": "y =", "path": "pkg"}, allowed).strip() == "pkg/a.py:2:y = 2"
    assert run_tool(tmp_path, "bash", {"cmd": "echo hi"}, allowed) == "hi\n"
    # 退出码非零不算工具失败：输出和退出码交回给模型（和天枢一样）
    assert run_tool(tmp_path, "bash", {"cmd": "echo 没过 >&2; exit 3"}, allowed) == "没过\n\n[退出码 3]\n"
    # read_file 读不存在的文件：和天枢沙箱里的 head 报错一字不差；grep 没匹配不算失败
    assert run_tool(tmp_path, "read_file", {"path": "inst/x.csv"}, allowed) == (
        "head: cannot open 'inst/x.csv' for reading: No such file or directory\n\n[退出码 1]\n"
    )
    assert run_tool(tmp_path, "grep", {"pattern": "不存在的文字"}, allowed) == ""
    for name, args, status in [
        ("read_file", {"path": "../etc/passwd"}, 403),
        ("read_file", {}, 400),
        ("bash", {"cmd": "true"}, 403),  # 不在 allowed 里
    ]:
        with pytest.raises(ToolError) as e:
            run_tool(tmp_path, name, args, allowed if status != 403 or name != "bash" else ["read_file"])
        assert e.value.status == status, (name, args)


def test_tool_failure_goes_into_history(tmp_path):
    """工具失败时，失败原因写进历史让模型看到（和天枢版 think() 一样），不中断。"""
    srv, url = mock([])
    mock_llm.Handler.script = ['{"tool": "read_file", "args": {"path": "../x"}}', "知道了"]
    mock_llm.Handler.turn = 0
    try:
        a = Agent("t-1", "tester", "【角色：tester】", LLM(Backend("m", url, "mock")), tmp_path, ["read_file"])
        text, results = a.think(["read_file"], 5)
    finally:
        srv.shutdown()
        srv.server_close()
        mock_llm.Handler.script = ["好的，任务完成。"]
    assert text == "知道了" and results == []
    assert a.messages[2] == {"role": "user", "content": "工具 read_file 没有成功（403）：路径不在仓库里"}


def test_repeat_failed_call_not_executed(tmp_path):
    """上一次失败的工具调用原样再发：不执行，提示换写法；换了参数照常执行（和天枢版 think 一样）。"""
    from b0.agent import REPEAT_HINT

    srv, url = mock([])
    bad = '{"tool": "bash", "args": {"cmd": "exit 3"}}'
    mock_llm.Handler.script = [bad, bad, '{"tool": "bash", "args": {"cmd": "echo ok"}}', "好了"]
    mock_llm.Handler.turn = 0
    try:
        a = Agent("t-1", "coder", "【角色：coder】", LLM(Backend("m", url, "mock")), tmp_path, ["bash"])
        text, results = a.think(["bash"], 6)
    finally:
        srv.shutdown()
        srv.server_close()
    users = [m["content"] for m in a.messages if m["role"] == "user"]
    assert text == "好了" and len(results) == 2
    assert users == ["工具结果：\n\n[退出码 3]\n", REPEAT_HINT, "工具结果：\nok\n"]


def test_repeat_hint_same_everywhere():
    """护栏的提示在天枢两个场景和 B0 里一字不差。"""
    import b0.agent as b0_agent
    import common as swe_common  # scenarios/swe/agents/common.py（b0.swe 已加进 sys.path）
    import roles as data_roles

    assert b0_agent.REPEAT_HINT == data_roles.REPEAT_HINT == swe_common.REPEAT_HINT
    assert b0_agent.MAX_REPEATS == swe_common.MAX_REPEATS == data_roles.MAX_REPEATS == 2


def test_repeat_failed_call_gives_up(tmp_path):
    """连续拦下 MAX_REPEATS 次还在原样重发：按步数用完结束，不再把上下文越滚越长。"""
    from b0.agent import StepLimitError

    srv, url = mock([])
    bad = '{"tool": "bash", "args": {"cmd": "exit 3"}}'
    mock_llm.Handler.script = [bad, bad, bad, "不该走到这里"]
    mock_llm.Handler.turn = 0
    try:
        a = Agent("t-1", "coder", "【角色：coder】", LLM(Backend("m", url, "mock")), tmp_path, ["bash"])
        with pytest.raises(StepLimitError, match="连续 3 次"):
            a.think(["bash"], 10)
    finally:
        srv.shutdown()
        srv.server_close()


def test_parse_args_defaults():
    a = b0swe.parse(["--task", "x"])
    assert isinstance(a, argparse.Namespace) and a.config == "B0" and a.backend == ""


def test_parse_tool_call_qwen3_like_gateway():
    """和 internal/gateway/reply_test.go 的 TestParseToolCallQwen3 同一组输入。"""
    reply = (
        "<think>\n先读文件，再搜索。\n</think>\n\n"
        '{"tool": "read_file", "args": {"path": "repo/calc.py"}}\n'
        '{"tool": "grep", "args": {"path": "repo", "pattern": "def add"}}\n'
        '{"tool": "none", "args": {"message": "add 做加法"}}'
    )
    assert parse_tool_call(reply) == {"name": "read_file", "args": {"path": "repo/calc.py"}}
    for s in (
        '{"tool": "none", "args": {"message": "完成"}}',
        "<think>想好了</think>\nadd 函数返回 a + b。",
        "<think>没写完的思考",
    ):
        assert parse_tool_call(s) is None
    assert parse_tool_call('```json\n{"tool": "list_dir", "args": {}}\n```\n后面的话') == {
        "name": "list_dir",
        "args": {},
    }


def test_extra_body_turns_off_thinking(tmp_path):
    """#9：B0 和网关读同一项 extra_body，请求体里一样带 chat_template_kwargs；回复的思考块不进历史。"""
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    seen = {}

    class H(BaseHTTPRequestHandler):
        def do_POST(self):  # noqa: N802
            seen.update(json.loads(self.rfile.read(int(self.headers["Content-Length"]))))
            msg = {"role": "assistant", "content": "<think>\n想一想\n</think>\n\n结论是 42。"}
            data = json.dumps({"choices": [{"message": msg}], "usage": {"prompt_tokens": 3}}).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *a):
            pass

    be = Backend.from_config("vllm")
    assert be.extra_body == {"chat_template_kwargs": {"enable_thinking": False}}
    srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        be.base_url = f"http://127.0.0.1:{srv.server_address[1]}/v1"
        r = LLM(be).chat("a", [{"role": "user", "content": "hi"}], [])
    finally:
        srv.shutdown()
        srv.server_close()
    assert seen["chat_template_kwargs"] == {"enable_thinking": False} and seen["model"] == "qwen3-8b"
    assert r.text == r.history == "结论是 42。"
    cfg = tmp_path / "c.yaml"
    cfg.write_text("gateway:\n  default: x\n  backends:\n    - {name: x, base_url: http://h, extra_body: {model: y}}\n")
    with pytest.raises(ValueError, match="model"):
        Backend.from_config("x", cfg)
    assert drop_think("<think>没写完") == "<think>没写完"


def test_backend_timeout_is_deadline_not_crash(tmp_path):
    """12.16 补审：等模型回复时任务到点，要报 DeadlineError（swe.py、data.py 接住、记 success=0），
    不能漏出 TimeoutError 让脚本崩掉、不出 CSV 行（bench/run.py 会把它当 error 排除出成功率）。"""
    import socket
    import time

    from b0.llm import DeadlineError

    srv = socket.socket()
    srv.bind(("127.0.0.1", 0))
    srv.listen(1)  # 接受连接但一直不回
    try:
        url = f"http://127.0.0.1:{srv.getsockname()[1]}/v1"
        llm = LLM(Backend("m", url, "mock"), deadline=time.monotonic() + 0.5)
        with pytest.raises(DeadlineError):
            llm.chat("t-1", [{"role": "user", "content": "hi"}], [])
    finally:
        srv.close()


def test_backend_unreachable_still_gives_a_row(tmp_path):
    """后端连不上：B0 场景一照样出一行 success=0，不崩。"""
    import socket

    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()  # 这个端口没人听
    row = b0swe.run(
        b0swe.parse(["--task", "toolz-001", "--base-url", f"http://127.0.0.1:{port}/v1", "--workroot", str(tmp_path)])
    )
    assert row["success"] == 0


def test_tool_defs_key_order_matches_go():
    """网关的参数是 map[string]any，Go 编码时各层键按字母序；B0 发出的 JSON 要逐字一样（E2 token 差）。"""
    for t in ("bash", "read_file", "grep", "自定义"):
        p = tool_defs([t])[0]["function"]["parameters"]
        assert json.dumps(p, ensure_ascii=False) == json.dumps(p, ensure_ascii=False, sort_keys=True)
    assert list(tool_defs(["bash"])[0]["function"]["parameters"]) == ["properties", "required", "type"]
