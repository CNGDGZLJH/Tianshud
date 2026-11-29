"""bench/vllm_metrics.py 的测试：用 vLLM 0.8.5.post1 实际的 /metrics 输出做样本，probe 对着一个假服务跑。"""

import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import vllm_metrics  # noqa: E402

SAMPLE = Path(__file__).parent / "data" / "vllm-0.8.5-metrics.txt"


def test_summarize_real_output():
    s = vllm_metrics.summarize(vllm_metrics.parse(SAMPLE.read_text()))
    assert s["prefix_caching_enabled"] is True
    assert s["block_size"] == 16
    assert s["prefix_cache_queries"] == 4014
    assert s["prefix_cache_hits"] == 2007
    assert s["prefix_hit_rate"] == pytest.approx(0.5)
    assert s["prefix_hit_tokens"] == 2007 * 16
    assert s["num_preemptions"] == 0
    assert s["requests_finished"] == 4  # stop、length、abort 三个标签组合相加
    assert s["ttft_mean_s"] == pytest.approx(s["ttft_sum_s"] / 4)


def test_every_metric_name_exists_in_real_output():
    parsed = vllm_metrics.parse(SAMPLE.read_text())
    missing = [name for name in vllm_metrics.METRICS.values() if name not in parsed]
    assert missing == []


def test_parse_labels_and_timestamp():
    p = vllm_metrics.parse('a{x="1",y="q\\"uote"} 2.5 1700000000\nb 3\n# 注释\n')
    assert p["a"] == [({"x": "1", "y": 'q"uote'}, 2.5)]
    assert p["b"] == [({}, 3.0)]


def test_missing_metrics_are_none():
    s = vllm_metrics.summarize({})
    assert s["prefix_cache_hits"] is None
    assert s["prefix_hit_rate"] is None
    assert s["prefix_caching_enabled"] is None


def test_delta():
    a = {k: 0.0 for k in vllm_metrics.COUNTERS}
    b = dict(a, prefix_cache_queries=10.0, prefix_cache_hits=8.0, ttft_sum_s=0.2, ttft_count=2.0)
    d = vllm_metrics.delta(a, b)
    assert d["prefix_hit_rate"] == pytest.approx(0.8)
    assert d["ttft_mean_s"] == pytest.approx(0.1)


class _FakeVLLM(BaseHTTPRequestHandler):
    """只模拟 probe 用到的三个接口：同一个 prompt 第二次来时全部命中。"""

    seen = set()
    queries = hits = 0

    def log_message(self, *args):
        pass

    def _send(self, body, ctype="application/json"):
        data = body.encode()
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):  # noqa: N802（BaseHTTPRequestHandler 规定的名字）
        cls = type(self)
        if self.path == "/v1/models":
            self._send(json.dumps({"data": [{"id": "fake"}]}))
        else:
            self._send(
                'vllm:cache_config_info{block_size="16",enable_prefix_caching="True"} 1.0\n'
                f'vllm:gpu_prefix_cache_queries_total{{engine="0"}} {cls.queries}.0\n'
                f'vllm:gpu_prefix_cache_hits_total{{engine="0"}} {cls.hits}.0\n',
                "text/plain",
            )

    def do_POST(self):  # noqa: N802
        cls = type(self)
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        blocks = len(req["prompt"]) // 16
        cls.queries += blocks
        if req["prompt"] in cls.seen:
            cls.hits += blocks
        cls.seen.add(req["prompt"])
        self._send(json.dumps({"usage": {"prompt_tokens": blocks * 16}}))


def test_probe_second_round_hits():
    srv = ThreadingHTTPServer(("127.0.0.1", 0), _FakeVLLM)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        r = vllm_metrics.probe(f"http://127.0.0.1:{srv.server_port}", n_lines=20)
    finally:
        srv.shutdown()
    first, second = r["rounds"]
    assert r["model"] == "fake"
    assert first["prefix_cache_hits"] == 0
    assert second["prefix_cache_hits"] == second["prefix_cache_queries"] > 0


def test_main_unreachable(capsys):
    assert vllm_metrics.main(["--url", "http://127.0.0.1:9"]) == 1
    assert "错误" in capsys.readouterr().err
