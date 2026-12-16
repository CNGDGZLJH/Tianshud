"""bench/ch5_gateway_agent.py：第 5 章网关重试、熔断补测里的 Agent 程序（由 bench/ch5_gateway.py 派生）。

按固定间隔经 SDK 调模型（POST /v1/agents/{id}/llm），每次调用前后读模拟服务的 GET /stats，
算出这次调用在主后端、备用后端上各发了几次请求、主后端注入了几次 503，一次一行写进 JSONL。
"""

import argparse
import json
import sys
import time
import urllib.request
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "sdk" / "python"))
import tianshu  # noqa: E402


def stats(url):
    if not url:
        return {"requests": 0, "injected_503": 0}
    with urllib.request.urlopen(url.rstrip("/") + "/stats", timeout=5) as r:
        return json.load(r)


def classify(msg):
    if "熔断中" in msg:
        return "circuit_open"
    if "仍失败" in msg:
        return "retry_exhausted"
    return "other"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--sock", required=True)
    ap.add_argument("--primary", required=True, help="主后端模拟服务地址（不带 /v1）")
    ap.add_argument("--fallback", default="", help="备用后端模拟服务地址，没有就空")
    ap.add_argument("--out", required=True)
    ap.add_argument("--n", type=int, default=0, help="调用次数；0 表示按 --duration")
    ap.add_argument("--duration", type=float, default=0, help="持续秒数")
    ap.add_argument("--interval", type=float, default=1.0, help="一次调用结束到下一次开始的间隔（秒）")
    a = ap.parse_args()
    rt = tianshu.connect(sock=a.sock)
    me = rt.self()
    ctx = me.context()
    t_start = time.time()
    with open(a.out, "w") as f:
        i = 0
        while (a.n and i < a.n) or (not a.n and time.time() - t_start < a.duration):
            p0, f0 = stats(a.primary), stats(a.fallback)
            t0 = time.time()
            ok, status, err = True, 200, ""
            try:
                me.llm(ctx, messages=[{"role": "user", "content": f"第 {i} 次：请回一句话。"}])
            except tianshu.TianshuError as e:
                ok, status, err = False, e.status, str(e)
            t1 = time.time()
            p1, f1 = stats(a.primary), stats(a.fallback)
            row = {
                "i": i,
                "t": round(t0 - t_start, 3),
                "latency_ms": round((t1 - t0) * 1000, 1),
                "ok": ok,
                "status": status,
                "err_class": "" if ok else classify(err),
                "primary_req": p1["requests"] - p0["requests"],
                "primary_503": p1["injected_503"] - p0["injected_503"],
                "fallback_req": f1["requests"] - f0["requests"],
                "error": err[:300],
            }
            f.write(json.dumps(row, ensure_ascii=False) + "\n")
            f.flush()
            i += 1
            time.sleep(a.interval)
    me.exit("done")


if __name__ == "__main__":
    main()
