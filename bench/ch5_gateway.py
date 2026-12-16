"""bench/ch5_gateway.py：第 5 章补测，开着 tsctl chaos llm 时模型网关的重试与熔断（5.5 节表 5.6「模型 API 出错」一行）。

每次运行都重新起模拟服务（主后端，另配一个健康的备用后端时再起一个）和 tianshud，派生一个 Agent
（bench/ch5_gateway_agent.py）按固定间隔经 SDK 调模型；故障用 `bin/tsctl chaos llm --error-rate` 注入主后端。
网关配置用默认值：重试 3 次（退避 0.5、1、2 秒），用尽后熔断 30 秒。三种配置：

- tianshu：只有主后端；
- fallback：主后端配 fallback 指向一个健康的备用模拟服务；
- direct：不经网关，直接按同样的种子请求模拟服务（B0 的做法，不重试），作对照。

两组实验：
- steady：错误率固定（0、0.1、0.3、0.5），每次运行 N 次调用；
- timeline：0–20 秒正常，20–60 秒主后端全部 503（后端宕机），60 秒后恢复，看熔断、转备用和恢复的时间线。

用法（openEuler，root，仓库根目录，先 make build）：
    python3 bench/ch5_gateway.py --out /root/ch5-out/gw [--quick]
每次运行前拿 /root/oe-measure.lock 的共享锁和 /root/oe-daemon.lock（几路共用 oe 时排队），运行完就放。
"""

import argparse
import fcntl
import json
import os
import platform
import random
import shutil
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SOCK = "/run/tianshu/ch5gw.sock"
DATA = "/var/tmp/ch5gw-data"
PORT = 8931  # 主后端；备用后端用 PORT+1
LOCK = "/root/oe-daemon.lock"
MEASURE_LOCK = "/root/oe-measure.lock"  # 别的实验测延迟时独占；这里只拿共享锁


def config_text(fallback):
    head = []
    for line in (ROOT / "configs/dev.yaml").read_text().splitlines():
        if line.startswith("gateway:"):
            break
        if line.startswith("socket:"):
            line = f"socket: {SOCK}"
        elif line.startswith("data_dir:"):
            line = f"data_dir: {DATA}"
        elif line.startswith("enforcer:"):
            line = "enforcer: cgroup"
        head.append(line)
    gw = [
        "gateway:",
        "  default: primary",
        "  max_tokens: 0",
        "  backends:",
        "    - name: primary",
        f"      base_url: http://127.0.0.1:{PORT}/v1",
        "      model: mock",
        "      max_inflight: 16",
    ]
    if fallback:
        gw += [
            "      fallback: backup",
            "    - name: backup",
            f"      base_url: http://127.0.0.1:{PORT + 1}/v1",
            "      model: mock",
            "      max_inflight: 16",
        ]
    return "\n".join(head + gw) + "\n"


def http(method, path, body=None):
    cmd = ["curl", "-s", "--unix-socket", SOCK, "-X", method, "http://unix" + path]
    if body is not None:
        cmd += ["-H", "Content-Type: application/json", "-d", json.dumps(body)]
    out = subprocess.run(cmd, capture_output=True, text=True, check=True).stdout
    return json.loads(out) if out else None


def wait_port(port):
    for _ in range(100):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/stats", timeout=1).read()
            return
        except (urllib.error.URLError, ConnectionError):
            time.sleep(0.1)
    raise RuntimeError(f"模拟服务 :{port} 没起来")


def chaos(rate):
    subprocess.run(
        [str(ROOT / "bin/tsctl"), "chaos", "llm", "--error-rate", str(rate), "--url", f"http://127.0.0.1:{PORT}"],
        check=True,
        capture_output=True,
    )


def run_one(tmp, cfg, schedule, seed, n=0, duration=0.0, interval=1.0):
    """起模拟服务和 tianshud，派生 Agent 跑完，返回每次调用的记录。schedule 是 [(秒, 错误率)]。"""
    procs = []
    measf = open(MEASURE_LOCK, "a")
    fcntl.flock(measf, fcntl.LOCK_SH)
    lockf = open(LOCK, "a")
    fcntl.flock(lockf, fcntl.LOCK_EX)
    try:
        shutil.rmtree(DATA, ignore_errors=True)
        os.makedirs(os.path.dirname(SOCK), exist_ok=True)
        mock = [sys.executable, str(ROOT / "tools/mock_llm.py"), "--no-delay"]
        procs.append(
            subprocess.Popen(
                mock + ["--port", str(PORT), "--seed", str(seed), "--error-rate", str(schedule[0][1])],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
        )
        wait_port(PORT)
        if cfg == "fallback":
            procs.append(
                subprocess.Popen(mock + ["--port", str(PORT + 1)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            )
            wait_port(PORT + 1)
        conf = tmp / "config.yaml"
        conf.write_text(config_text(cfg == "fallback"))
        log = open(tmp / "tianshud.log", "a")
        procs.append(subprocess.Popen([str(ROOT / "bin/tianshud"), "-config", str(conf)], stdout=log, stderr=log))
        for _ in range(100):
            if os.path.exists(SOCK):
                try:
                    http("GET", "/v1/agents")
                    break
                except (subprocess.CalledProcessError, json.JSONDecodeError):
                    pass
            time.sleep(0.1)
        else:
            raise RuntimeError("tianshud 没起来：" + (tmp / "tianshud.log").read_text()[-2000:])
        out = tmp / f"calls-{cfg}-{seed}-{time.time_ns()}.jsonl"
        argv = [
            sys.executable,
            str(ROOT / "bench/ch5_gateway_agent.py"),
            "--sock",
            SOCK,
            "--primary",
            f"http://127.0.0.1:{PORT}",
            "--out",
            str(out),
            "--interval",
            str(interval),
        ]
        if cfg == "fallback":
            argv += ["--fallback", f"http://127.0.0.1:{PORT + 1}"]
        argv += ["--n", str(n)] if n else ["--duration", str(duration)]
        t0 = time.time()
        aid = http("POST", "/v1/agents", {"role": "planner", "cmd": argv})["id"]

        def flip():
            for at, rate in schedule[1:]:
                time.sleep(max(0.0, t0 + at - time.time()))
                chaos(rate)

        th = threading.Thread(target=flip, daemon=True)
        th.start()
        limit = (n * (interval + 4) if n else duration + 10) + 60
        state = ""
        while time.time() - t0 < limit:
            state = http("GET", f"/v1/agents/{aid}").get("state", "")
            if state in ("EXITED", "FAILED"):
                break
            time.sleep(0.5)
        if state != "EXITED":
            raise RuntimeError(f"Agent {aid} 没有正常结束（{state}）")
        th.join(timeout=5)
        return [json.loads(x) for x in out.read_text().splitlines()]
    finally:
        for p in reversed(procs):
            p.send_signal(signal.SIGTERM)
            try:
                p.wait(timeout=10)
            except subprocess.TimeoutExpired:
                p.kill()
        fcntl.flock(lockf, fcntl.LOCK_UN)
        lockf.close()
        fcntl.flock(measf, fcntl.LOCK_UN)
        measf.close()


def direct(rate, seed, n):
    """对照：不经网关，按同样的种子直接请求模拟服务，失败不重试（B0 的做法）。"""
    rng = random.Random(seed)  # 和 mock_llm 的抽样一样：每个请求抽一次
    return [{"i": i, "ok": not (rate and rng.random() < rate), "primary_req": 1} for i in range(n)]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--quick", action="store_true", help="冒烟：每档 1 个种子、10 次调用，时间线缩短")
    ap.add_argument("--only", choices=["steady", "timeline"], default="")
    a = ap.parse_args()
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    tmp = out / "tmp"
    tmp.mkdir(exist_ok=True)
    rates = [0.0, 0.1, 0.3, 0.5]
    seeds = [1] if a.quick else [1, 2, 3]
    n = 10 if a.quick else 60
    rows = []

    def save():
        with open(out / "calls.jsonl", "w") as f:
            for r in rows:
                f.write(json.dumps(r, ensure_ascii=False) + "\n")

    if a.only in ("", "steady"):
        for rate in rates:
            for seed in seeds:
                for r in direct(rate, seed, n):
                    rows.append({"exp": "steady", "cfg": "direct", "rate": rate, "seed": seed, **r})
                for cfg in ["tianshu", "fallback"]:
                    if cfg == "fallback" and rate == 0:
                        continue
                    t = time.time()
                    for r in run_one(tmp, cfg, [(0, rate)], seed, n=n):
                        rows.append({"exp": "steady", "cfg": cfg, "rate": rate, "seed": seed, **r})
                    print(f"steady {cfg} rate={rate} seed={seed}：{time.time() - t:.0f} 秒", flush=True)
                    save()
    if a.only in ("", "timeline"):
        sched = [(0, 0.0), (20, 1.0), (60, 0.0)]
        dur = 110.0
        if a.quick:
            sched, dur = [(0, 0.0), (5, 1.0), (15, 0.0)], 25.0
        for cfg in ["tianshu", "fallback"]:
            for r in run_one(tmp, cfg, sched, 1, duration=dur, interval=1.0):
                rows.append({"exp": "timeline", "cfg": cfg, "rate": -1, "seed": 1, **r})
            print(f"timeline {cfg} 完成", flush=True)
            save()
    save()
    commit = subprocess.run(["git", "rev-parse", "--short", "HEAD"], cwd=ROOT, capture_output=True, text=True)
    meta = {
        "experiment": "ch5-gateway-chaos",
        "date": time.strftime("%Y-%m-%d %H:%M:%S %z"),
        "host": platform.node(),
        "kernel": platform.release(),
        "commit": commit.stdout.strip() or os.environ.get("TIANSHU_COMMIT", ""),
        "gateway": {"retries": 3, "backoff_s": [0.5, 1, 2], "breaker_s": 30},
        "steady": {"rates": rates, "seeds": seeds, "calls_per_run": n, "interval_s": 1.0},
        "timeline": {"schedule": "0-20s 0%，20-60s 100%，60s 后 0%", "duration_s": 110, "interval_s": 1.0},
        "mock": "tools/mock_llm.py --no-delay（503 注入按 --seed 抽样）",
    }
    (out / "meta.json").write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n")
    print("写好", out / "calls.jsonl")


if __name__ == "__main__":
    main()
