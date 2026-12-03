"""bench/e7_noop.py：E7 的「空操作系统调用」延迟（表 9.1）。

Agent 每次陷入 tianshud 都是一次 Unix socket 上的 HTTP 请求。这里用 SDK 的 Client（和 Agent 程序走同一条路：
一次请求一个连接）反复发一个几乎不做事的请求，测每次往返的延迟：

  --mode api       发给真的 tianshud（默认 GET /v1/agents；在刚启动、没有 Agent 的 tianshud 上它只返回 []）；
  --mode baseline  发给本进程里起的一个最小 HTTP 服务（同样走 Unix socket，只回 []），
                   是「SDK + Unix socket + HTTP」本身的下限，两者之差就是 tianshud 处理一次请求的开销。

输出一行 JSON（bench/run.py 直接收）：latency_us（均值）、latency_us_p50、latency_us_p95、latency_us_p99、n。
用法：python3 bench/e7_noop.py --mode api --sock /run/tianshu/tianshud.sock --n 5000
负责人：安南。
"""

from __future__ import annotations

import argparse
import json
import os
import socketserver
import statistics
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "sdk" / "python"))
from tianshu.client import Client  # noqa: E402


class _Empty(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):  # noqa: N802  http.server 的约定
        body = b"[]"
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def address_string(self):
        return "unix"

    def log_message(self, *args):
        pass


class _UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def baseline_server(path: str) -> _UnixServer:
    srv = _UnixServer(path, _Empty)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def pct(xs: list[float], q: float) -> float:
    s = sorted(xs)
    return s[min(len(s) - 1, int(q * len(s)))]


def measure(sock: str, path: str, n: int, warmup: int) -> dict:
    c = Client(sock=sock, agent_id="", timeout=10)
    for _ in range(warmup):
        c.request("GET", path)
    lat = []
    for _ in range(n):
        t0 = time.perf_counter_ns()
        c.request("GET", path)
        lat.append((time.perf_counter_ns() - t0) / 1000)
    return {
        "latency_us": round(statistics.fmean(lat), 2),
        "latency_us_p50": round(pct(lat, 0.50), 2),
        "latency_us_p95": round(pct(lat, 0.95), 2),
        "latency_us_p99": round(pct(lat, 0.99), 2),
        "n": n,
        "path": path,
    }


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="E7：空操作系统调用的延迟")
    ap.add_argument("--mode", choices=["api", "baseline"], default="api")
    ap.add_argument("--sock", default=os.environ.get("TIANSHU_SOCK", "/run/tianshu/tianshud.sock"))
    ap.add_argument("--path", default="/v1/agents")
    ap.add_argument("--n", type=int, default=5000)
    ap.add_argument("--warmup", type=int, default=200)
    a = ap.parse_args(argv)
    if a.mode == "baseline":
        with tempfile.TemporaryDirectory() as d:
            sock = os.path.join(d, "noop.sock")
            srv = baseline_server(sock)
            try:
                row = measure(sock, a.path, a.n, a.warmup)
            finally:
                srv.shutdown()
                srv.server_close()
    else:
        if not os.path.exists(a.sock):
            print(
                f"没有找到 tianshud 的 socket {a.sock}，先起 tianshud（make run 或 sudo bin/tianshud）", file=sys.stderr
            )
            return 1
        row = measure(a.sock, a.path, a.n, a.warmup)
    row["mode"] = a.mode
    print(json.dumps(row, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(main())
