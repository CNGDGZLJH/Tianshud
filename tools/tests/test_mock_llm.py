"""模拟模型服务的测试：同一个请求发两次，第二次的 prompt_cache_hit_tokens 大于 0。"""

import json
import sys
import threading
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
