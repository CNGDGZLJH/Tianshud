"""bench/e7_noop.py：E7 的「空操作系统调用」延迟（表 9.1）。

Agent 每次陷入 tianshud 都是一次 Unix socket 上的 HTTP 请求。这里用 SDK 的 Client（和 Agent 程序走同一条路：
一次请求一个连接）反复发一个几乎不做事的请求，测每次往返的延迟：

  --mode api       发给真的 tianshud（默认 GET /v1/agents；在刚启动、没有 Agent 的 tianshud 上它只返回 []）；
  --mode baseline  发给另起一个进程的 Go 最小服务 bench/e7noop（和 tianshud 同一套 net/http、同样走 Unix socket，
                   只回 []），是「SDK + Unix socket + Go HTTP」本身的下限，两者之差就是 tianshud 处理一次请求的开销。
                   优先用 bin/e7noop（go build -o bin/ ./bench/e7noop），没有就临时编一份。
  --mode baseline-py  发给本进程线程里起的 Python 最小服务。它和客户端抢同一把 GIL，Python 的 HTTP 解析又慢，
                   12.03 预跑里比真 tianshud 还慢 2.8 倍，当不了下限，只留着对照，不进 E7 的图。

输出一行 JSON（bench/run.py 直接收）：latency_us（均值）、latency_us_p50、latency_us_p95、latency_us_p99、n。
用法：python3 bench/e7_noop.py --mode api --sock /run/tianshu/tianshud.sock --n 5000
负责人：安南。
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import socketserver
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "sdk" / "python"))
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


def go_baseline(path: str, workdir: str) -> subprocess.Popen:
    """起独立进程的 Go 最小服务，等 socket 出现再返回。"""
    exe = ROOT / "bin" / "e7noop"
    if not exe.exists():
        go = shutil.which("go")
        if go is None:
            raise RuntimeError("没有 bin/e7noop，也找不到 go 来编它：go build -o bin/ ./bench/e7noop")
        exe = Path(workdir) / "e7noop"
        subprocess.run([go, "build", "-o", str(exe), "./bench/e7noop"], cwd=ROOT, check=True)
    proc = subprocess.Popen([str(exe), "-sock", path])
    deadline = time.monotonic() + 10
    while not os.path.exists(path):
        if proc.poll() is not None or time.monotonic() > deadline:
            proc.kill()
            raise RuntimeError(f"e7noop 没有起来（退出码 {proc.poll()}）")
        time.sleep(0.01)
    return proc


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
    ap.add_argument("--mode", choices=["api", "baseline", "baseline-py"], default="api")
    ap.add_argument("--sock", default=os.environ.get("TIANSHU_SOCK", "/run/tianshu/tianshud.sock"))
    ap.add_argument("--path", default="/v1/agents")
    ap.add_argument("--n", type=int, default=5000)
    ap.add_argument("--warmup", type=int, default=200)
    a = ap.parse_args(argv)
    if a.mode == "baseline":
        with tempfile.TemporaryDirectory() as d:
            sock = os.path.join(d, "noop.sock")
            try:
                proc = go_baseline(sock, d)
            except (RuntimeError, subprocess.CalledProcessError) as e:
                print(f"起不了 baseline 服务：{e}", file=sys.stderr)
                return 1
            try:
                row = measure(sock, a.path, a.n, a.warmup)
            finally:
                proc.terminate()
                proc.wait(timeout=10)
    elif a.mode == "baseline-py":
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
