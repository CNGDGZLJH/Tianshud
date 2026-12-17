#!/usr/bin/env python3
"""录演示视频时给观测面板连续截图（在 linux 上运行，经 ssh -L 连 oe 上的 webpanel）。

用 headless Chrome 的 DevTools 协议，每隔 --interval 秒截一张 PNG，并记下四个区块（Agent 列表、任务 DAG、
安全面板、时间线）在页面上的位置，供 render.py 裁切放大。面板没起来（/api/snapshot 连不上）时不截。
    python3 docs/video/panel_cap.py --url http://127.0.0.1:18088/ --out DIR
收到 SIGTERM 退出。输出：DIR/<linux 时间戳>.png 和 DIR/index.jsonl（每行 t、png、rects、scale）。
"""

from __future__ import annotations

import argparse
import base64
import json
import signal
import subprocess
import tempfile
import time
import urllib.request
from pathlib import Path

import websocket

NOPROXY = urllib.request.build_opener(urllib.request.ProxyHandler({}))
RECTS_JS = """JSON.stringify((() => {
  const r = {}, s = [...document.querySelectorAll('section.panel')];
  const names = ['agents', 'dag', 'security', 'timeline'];
  s.forEach((e, i) => { const b = e.getBoundingClientRect();
    r[names[i] || ("s" + i)] = [b.x, b.y, b.width, b.height]; });
  r.full = [0, 0, document.documentElement.scrollWidth, document.documentElement.scrollHeight];
  return r; })())"""


class CDP:
    def __init__(self, ws_url: str):
        self.ws = websocket.create_connection(ws_url, suppress_origin=True, timeout=30)
        self.n = 0

    def call(self, method: str, **params):
        self.n += 1
        self.ws.send(json.dumps({"id": self.n, "method": method, "params": params}))
        while True:
            m = json.loads(self.ws.recv())
            if m.get("id") == self.n:
                if "error" in m:
                    raise RuntimeError(f"{method}: {m['error']}")
                return m.get("result", {})


def up(url: str) -> bool:
    try:
        NOPROXY.open(url.rstrip("/") + "/api/snapshot", timeout=2).read()
        return True
    except OSError:
        return False


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--url", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--port", type=int, default=9333)
    ap.add_argument("--width", type=int, default=1600)
    ap.add_argument("--height", type=int, default=1080)
    ap.add_argument("--scale", type=float, default=1.5)
    ap.add_argument("--interval", type=float, default=0.5)
    a = ap.parse_args()
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    prof = tempfile.mkdtemp(prefix="panelcap-")
    chrome = subprocess.Popen(
        [
            "/usr/bin/google-chrome",
            "--headless=new",
            "--no-proxy-server",
            "--remote-allow-origins=*",
            f"--remote-debugging-port={a.port}",
            f"--user-data-dir={prof}",
            "--hide-scrollbars",
            f"--window-size={a.width},{a.height}",
            "about:blank",
        ],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    stop = []
    signal.signal(signal.SIGTERM, lambda *_: stop.append(1))
    try:
        page = None
        for _ in range(100):
            try:
                pages = json.load(NOPROXY.open(f"http://127.0.0.1:{a.port}/json", timeout=2))
                page = next(p for p in pages if p.get("type") == "page")
                break
            except (OSError, StopIteration, ValueError):
                time.sleep(0.2)
        cdp = CDP(page["webSocketDebuggerUrl"])
        cdp.call(
            "Emulation.setDeviceMetricsOverride",
            width=a.width,
            height=a.height,
            deviceScaleFactor=a.scale,
            mobile=False,
        )
        live = False
        idx = (out / "index.jsonl").open("a")
        while not stop:
            t0 = time.time()
            if not up(a.url):
                live = False
                time.sleep(1)
                continue
            if not live:
                cdp.call("Page.navigate", url=a.url)
                time.sleep(2)
                live = True
            t = time.time()
            try:
                shot = cdp.call("Page.captureScreenshot", format="png")
                rects = json.loads(cdp.call("Runtime.evaluate", expression=RECTS_JS)["result"]["value"])
            except (websocket.WebSocketException, OSError):
                if stop:  # 收尾时 Chrome 可能先退出
                    break
                raise
            name = f"{t:.3f}.png"
            (out / name).write_bytes(base64.b64decode(shot["data"]))
            idx.write(json.dumps({"t": t, "png": name, "rects": rects, "scale": a.scale}) + "\n")
            idx.flush()
            time.sleep(max(0.0, a.interval - (time.time() - t0)))
    finally:
        chrome.terminate()
        chrome.wait(10)


if __name__ == "__main__":
    main()
