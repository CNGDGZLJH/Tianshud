"""模拟模型服务的测试：同一个请求发两次，第二次的 prompt_cache_hit_tokens 大于 0。"""

import json
import sys
import threading
import urllib.error
import urllib.request
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import mock_llm  # noqa: E402


@pytest.fixture
def server():
    srv = mock_llm.make_server(port=0, script=["第一句", "第二句"], delay=False)
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    yield f"http://127.0.0.1:{srv.server_address[1]}/v1"
    srv.shutdown()
    srv.server_close()


def chat(base, messages):
    req = urllib.request.Request(
        base + "/chat/completions",
        data=json.dumps({"model": "mock", "messages": messages}).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.load(r)


def test_prefix_cache_hit(server):
    msgs = [{"role": "system", "content": "你是天枢上的 Coder。" * 40}, {"role": "user", "content": "修 bug"}]
    first = chat(server, msgs)
    second = chat(server, msgs)
    assert first["usage"]["prompt_cache_hit_tokens"] == 0
    assert second["usage"]["prompt_cache_hit_tokens"] > 0
    u = second["usage"]
    assert u["prompt_cache_hit_tokens"] + u["prompt_cache_miss_tokens"] == u["prompt_tokens"]


def test_script_cycles(server):
    msgs = [{"role": "user", "content": "你好"}]
    replies = [chat(server, msgs)["choices"][0]["message"]["content"] for _ in range(3)]
    assert replies == ["第一句", "第二句", "第一句"]


def test_rules_pick_by_marker_and_turn(tmp_path):
    """按规则的剧本：按标记挑规则，按已有的 assistant 消息条数挑第几条回复，对象回复转成 JSON。"""
    f = tmp_path / "coder.json"
    f.write_text(
        json.dumps(
            {
                "role": "coder",
                "rules": [
                    {
                        "when": ["【角色：coder】", "【任务：t-1】"],
                        "replies": [{"tool": "bash", "args": {"cmd": "ls"}}, "改好了"],
                    },
                    {"when": ["【角色：coder】"], "replies": ["别的任务"]},
                ],
            },
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )
    seq, rules = mock_llm.load_scripts([f])
    assert seq == [] and len(rules) == 2
    srv = mock_llm.make_server(port=0, delay=False, rules=rules)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_address[1]}/v1"
    try:
        sys_msg = {"role": "system", "content": "【角色：coder】"}
        task = {"role": "user", "content": "【任务：t-1】修 bug"}
        first = chat(base, [sys_msg, task])["choices"][0]["message"]["content"]
        assert json.loads(first) == {"tool": "bash", "args": {"cmd": "ls"}}
        history = [sys_msg, task, {"role": "assistant", "content": first}, {"role": "tool", "content": "a.py"}]
        assert chat(base, history)["choices"][0]["message"]["content"] == "改好了"
        # 超出回复条数时一直给最后一条
        history += [{"role": "assistant", "content": "改好了"}, {"role": "user", "content": "再看看"}]
        assert chat(base, history)["choices"][0]["message"]["content"] == "改好了"
        other = [sys_msg, {"role": "user", "content": "【任务：t-2】"}]
        assert chat(base, other)["choices"][0]["message"]["content"] == "别的任务"
    finally:
        srv.shutdown()
        srv.server_close()


def test_load_scripts_rejects_bad_file(tmp_path):
    f = tmp_path / "bad.json"
    f.write_text('{"replies": []}', encoding="utf-8")
    with pytest.raises(ValueError):
        mock_llm.load_scripts([f])


def test_output_length_marker(server):
    """最后一条消息带「【输出：N】」时回复 N 个 token；不带时照常按剧本。"""
    r = chat(server, [{"role": "user", "content": "随便说点什么【输出：37】"}])
    assert r["usage"]["completion_tokens"] == 37
    r = chat(server, [{"role": "user", "content": "【输出：5】"}, {"role": "user", "content": "这次不带"}])
    assert r["choices"][0]["message"]["content"] in ("第一句", "第二句")


def test_prefix_cache_lru_capacity():
    """--cache-blocks 给了容量时按 LRU 淘汰，最久没用的前缀不再命中。"""
    import mock_llm

    c = mock_llm.PrefixCache(capacity=2)
    a, b = "a" * mock_llm.CHUNK, "b" * mock_llm.CHUNK
    c.hits(a)
    assert c.hits(a)[0] > 0
    c.hits(b)
    c.hits(b + b)  # 第三块挤掉最久没用的 a
    assert c.hits(a)[0] == 0


def post_chaos(base, rate):
    req = urllib.request.Request(
        base[: -len("/v1")] + "/chaos",
        data=json.dumps({"error_rate": rate}).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.load(r)


def test_chaos_error_rate(server):
    """tsctl chaos llm：error_rate=1 时全部 503，设回 0 后恢复。"""
    assert post_chaos(server, 1.0) == {"error_rate": 1.0}
    with pytest.raises(urllib.error.HTTPError) as e:
        chat(server, [{"role": "user", "content": "你好"}])
    assert e.value.code == 503
    post_chaos(server, 0)
    assert chat(server, [{"role": "user", "content": "你好"}])["choices"]


def test_chaos_rejects_bad_rate(server):
    with pytest.raises(urllib.error.HTTPError) as e:
        post_chaos(server, 1.5)
    assert e.value.code == 400


def get_stats(base):
    with urllib.request.urlopen(base[: -len("/v1")] + "/stats", timeout=5) as r:
        return json.load(r)


def test_stats_count_requests_and_injected(server):
    """GET /stats：收到几次模型请求、其中注入了几次 503（第 5 章网关重试补测靠它算重试次数）。"""
    assert get_stats(server) == {"requests": 0, "injected_503": 0, "error_rate": 0.0}
    chat(server, [{"role": "user", "content": "你好"}])
    post_chaos(server, 1.0)
    for _ in range(3):
        with pytest.raises(urllib.error.HTTPError):
            chat(server, [{"role": "user", "content": "你好"}])
    assert get_stats(server) == {"requests": 4, "injected_503": 3, "error_rate": 1.0}


def test_get_other_path_is_404_not_disconnect(server):
    """GET 别的路径回 404（中文说明在正文里），不能因为状态行编码失败而断连：驱动靠它探活。"""
    with pytest.raises(urllib.error.HTTPError) as e:
        urllib.request.urlopen(server + "/models", timeout=5)
    assert e.value.code == 404
    assert "GET 只支持 /stats" in e.value.read().decode("utf-8")


def test_seed_makes_injection_reproducible():
    """同一个种子、同样的请求序列，注入 503 的位置一样。"""
    seen = []
    for _ in range(2):
        srv = mock_llm.make_server(port=0, delay=False, error_rate=0.5, seed=7)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        base = f"http://127.0.0.1:{srv.server_address[1]}/v1"
        codes = []
        for _ in range(20):
            try:
                chat(base, [{"role": "user", "content": "你好"}])
                codes.append(200)
            except urllib.error.HTTPError as e:
                codes.append(e.code)
        srv.shutdown()
        srv.server_close()
        seen.append(codes)
    assert seen[0] == seen[1]
    assert 503 in seen[0] and 200 in seen[0]
