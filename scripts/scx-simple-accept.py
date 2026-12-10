#!/usr/bin/env python3
"""独立 scx_simple 冒烟：只停止本脚本创建的加载器，记录前中后状态。"""

import argparse
import hashlib
import json
import os
import platform
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STATE = Path("/sys/kernel/sched_ext/state")
OPS = Path("/sys/kernel/sched_ext/root/ops")


def snapshot():
    return {"state": STATE.read_text().strip(), "ops": OPS.read_text().strip() if OPS.exists() else ""}


def git_value(*args):
    result = subprocess.run(["git", "-c", f"safe.directory={ROOT}", *args], cwd=ROOT, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(result.stderr.strip())
    return result.stdout.strip()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--loader", required=True, type=Path)
    args = parser.parse_args()
    if os.geteuid() != 0:
        parser.error("需要 root 挂载调度器")
    loader = args.loader.resolve(strict=True)
    if not os.access(loader, os.X_OK):
        parser.error("加载器不可执行")
    before = snapshot()
    if before["state"] != "disabled":
        parser.error(f"已有策略，拒绝替换：{before}")
    out = Path(tempfile.mkdtemp(prefix="tianshu-scx-simple-", dir="/var/tmp"))
    record = {
        "status": "FAIL",
        "before": before,
        "kernel": platform.release(),
        "os_release": Path("/etc/os-release").read_text(),
        "commit": git_value("rev-parse", "HEAD"),
        "worktree_status": git_value("status", "--porcelain"),
        "loader": str(loader),
        "loader_sha256": hashlib.sha256(loader.read_bytes()).hexdigest(),
    }
    process = None
    try:
        with (out / "loader.log").open("w") as log:
            process = subprocess.Popen([str(loader)], stdout=log, stderr=subprocess.STDOUT)
            deadline = time.monotonic() + 10
            while True:
                during = snapshot()
                if process.poll() is not None:
                    raise RuntimeError(f"加载器提前退出：{process.returncode}")
                if during["state"] == "enabled":
                    if during["ops"] != "simple":
                        raise RuntimeError(f"意外策略名：{during}")
                    break
                if time.monotonic() >= deadline:
                    raise RuntimeError("10 秒内未启用 simple 策略")
                time.sleep(0.1)
            record["during"] = during
            workload = "import time; end=time.monotonic()+1; n=0\n" "while time.monotonic()<end: n+=1\n" "print(n)"
            result = subprocess.run(
                [sys.executable, "-c", workload],
                capture_output=True,
                text=True,
                timeout=10,
                check=True,
            )
            record["workload_iterations"] = int(result.stdout.strip())
            if record["workload_iterations"] <= 0 or process.poll() is not None or snapshot() != during:
                raise RuntimeError("负载执行期间策略未保持启用")
            process.send_signal(signal.SIGINT)
            record["loader_exit"] = process.wait(timeout=10)
            deadline = time.monotonic() + 5
            while snapshot()["state"] != "disabled" and time.monotonic() < deadline:
                time.sleep(0.1)
            record["after"] = snapshot()
            if record["loader_exit"] != 0 or record["after"]["state"] != "disabled":
                raise RuntimeError("加载器未正常退出或策略未卸载")
            record["status"] = "PASS"
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
        record["error"] = str(exc)
    finally:
        if process is not None and process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        record["final"] = snapshot()
        (out / "result.json").write_text(json.dumps(record, ensure_ascii=False, indent=2) + "\n")
        print(f"{record['status']}: {out}")
        if "error" in record:
            print(record["error"], file=sys.stderr)
    return 0 if record["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
