"""运行一组场景三实验，输出 bench 可读取的一行 JSON。"""

from __future__ import annotations

import argparse
import csv
import fcntl
import json
import math
import os
import re
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time
from contextlib import ExitStack
from datetime import datetime
from pathlib import Path

from e1_timing import collect_timings

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))
from scx_policy import decode_policy, loader_args  # noqa: E402

SCX = Path("/sys/kernel/sched_ext")


def wait_for(proc, predicate, label):
    end = time.monotonic() + 15
    while proc.poll() is None and time.monotonic() < end:
        if result := predicate():
            return result
        time.sleep(0.05)
    raise RuntimeError(f"{label}启动失败或超时（退出码 {proc.poll()}）")


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def cleanup_cgroup(group):
    if not group.exists():
        return
    (group / "cgroup.kill").write_text("1")
    end = time.monotonic() + 5
    while True:
        try:
            for child in group.iterdir():
                if child.is_dir():
                    child.rmdir()
            group.rmdir()
            return
        except OSError:
            if time.monotonic() >= end:
                raise
            time.sleep(0.05)


def metrics(pid):
    # comm 可含空格或括号，从最后一个右括号之后取 stat 字段 14、15。
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    rss = int(Path(f"/proc/{pid}/statm").read_text().split()[1]) * os.sysconf("SC_PAGE_SIZE")
    return int(fields[11]) + int(fields[12]), rss / (1 << 20)


def sample_run(proc, daemon, verify, timeout_s):
    started = time.monotonic()
    ticks, peak = metrics(daemon.pid)
    verify()
    while proc.poll() is None:
        if time.monotonic() - started > timeout_s + 30:
            raise RuntimeError("场景三进程超时")
        end_ticks, rss = metrics(daemon.pid)
        peak = max(peak, rss)
        verify()
        time.sleep(0.1)
    end_ticks, rss = metrics(daemon.pid)
    verify()
    cpu_pct = 100 * (end_ticks - ticks) / os.sysconf("SC_CLK_TCK") / (time.monotonic() - started)
    return round(cpu_pct, 3), round(max(peak, rss), 3)


def agent_p95(db_path, expected):
    """从首次启动到正常退出，按 Agent 计算最近秩 P95。"""
    with ExitStack() as stack:
        db = sqlite3.connect(db_path.as_uri() + "?mode=ro", uri=True)
        stack.callback(db.close)
        rows = db.execute(
            "SELECT agent_id, reason, at FROM transitions "
            "WHERE (to_s = 'READY' AND reason = 'spawn') "
            "OR (to_s = 'EXITED' AND reason = 'done') ORDER BY seq"
        )
        started, durations = {}, {}
        for agent_id, reason, stamp in rows:
            instant = datetime.fromisoformat(stamp)
            if reason == "spawn":
                started.setdefault(agent_id, instant)
            elif agent_id in started:
                durations[agent_id] = (instant - started[agent_id]).total_seconds() * 1000
    if len(durations) != expected or not durations:
        raise ValueError("正常退出的 Agent 延迟样本数量与完成任务数不符")
    return round(sorted(durations.values())[math.ceil(0.95 * expected) - 1], 3)


def run(args):
    if os.geteuid() != 0:
        raise RuntimeError("场景三实验需要 root 创建测试 cgroup")
    if args.enforcer == "sched_ext" and not (SCX / "state").exists():
        raise RuntimeError("当前内核缺少 sched_ext")
    if (SCX / "state").exists() and (SCX / "state").read_text().strip() != "disabled":
        raise RuntimeError("请在专用测试机上先停止当前 sched_ext 策略，再运行实验")
    # 短路径避免撞上 Unix socket 的路径长度限制，临时目录同时保留诊断日志。
    work = Path(tempfile.mkdtemp(prefix="ts-bench-", dir="/var/tmp"))
    print(f"场景三运行日志 {work}", file=sys.stderr)
    suffix = work.name.removeprefix("ts-bench-").replace("_", "0")
    group = Path("/sys/fs/cgroup") / f"tianshu-bench-{suffix}"
    sock = work / "run.sock"
    env = dict(os.environ, TIANSHU_SOCK=str(sock))
    timing_dir = work / "timings"
    env.pop("TIANSHU_E1_TIMING_DIR", None)
    if args.preset == "e1":
        timing_dir.mkdir()
        env["TIANSHU_E1_TIMING_DIR"] = str(timing_dir)
    with ExitStack() as stack:
        lock = stack.enter_context(Path("/run/tianshu-synth-bench.lock").open("a"))
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if group.exists():
            raise RuntimeError(f"实验 cgroup 已存在 {group}")

        def launch(name, cmd):
            log = stack.enter_context((work / f"{name}.log").open("w"))
            proc = subprocess.Popen(cmd, cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
            stack.callback(stop, proc)
            return proc

        def state():
            return (SCX / "state").read_text().strip() if (SCX / "state").exists() else "disabled"

        def scx_ready():
            return state() == "enabled" and (SCX / "root/ops").read_text().strip() == "tianshu"

        if state() != "disabled":
            raise RuntimeError("已有 sched_ext 策略在运行")
        if args.enforcer == "sched_ext":
            params = loader_args(args.scx_params) if args.scx_params is not None else []
            loader = launch("scx", [str(args.scx_loader or "bin/scx_tianshu"), *params])
            try:
                wait_for(loader, scx_ready, "scx_tianshu")
            except RuntimeError as err:
                raise RuntimeError(f"{err}\n{(work / 'scx.log').read_text()}") from err

        mock = launch("mock", [sys.executable, "tools/mock_llm.py", "--port", "0"])
        port = wait_for(mock, lambda: re.search(r"127\.0\.0\.1:(\d+)/v1", (work / "mock.log").read_text()), "模拟服务")
        cfg = {
            "socket": str(sock),
            "data_dir": str(work / "data"),
            "policies_dir": "policies",
            "enforcer": args.enforcer,
            "experiment": {
                "cgroup": group.name,
                "order": args.order,
                "admission": args.admission == "on",
                "memory_mib": args.memory_mib,
            },
            "gateway": {
                "default": "mock",
                "backends": [
                    {"name": "mock", "base_url": f"http://127.0.0.1:{port[1]}/v1", "model": "mock", "max_inflight": 16}
                ],
            },
        }
        config_path = work / "config.json"
        config_path.write_text(json.dumps(cfg))
        stack.callback(cleanup_cgroup, group)
        daemon = launch("tianshud", ["bin/tianshud", "-config", str(config_path)])
        actual = wait_for(
            daemon, lambda: re.search(r"\benforcer=(\S+)", (work / "tianshud.log").read_text()), "tianshud"
        )[1]

        def verify():
            if daemon.poll() is not None:
                raise RuntimeError("tianshud 在采样时退出")
            if actual != args.enforcer:
                raise RuntimeError(f"实际执行器 {actual} 与实验配置 {args.enforcer} 不符")
            if not (scx_ready() if actual == "sched_ext" else state() == "disabled"):
                raise RuntimeError("采样时内核调度策略与实验配置不符")

        verify()
        proc = launch(
            "scenario",
            [
                sys.executable,
                "scenarios/synth/run.py",
                "--preset",
                args.preset,
                "--n-agents",
                str(args.n_agents),
                "--seed",
                str(args.seed),
                "--timeout",
                str(args.timeout),
                # 保证每个任务的估算内存（工具上限 + 64 MiB）小于最低容量档。
                *(["--mem-mb-max", "384"] if args.preset == "e1" else []),
                "--workroot",
                str(work / "work"),
                "--keep",
                "--header",
            ],
        )
        cpu, rss = sample_run(proc, daemon, verify, args.timeout)
        if proc.returncode:
            raise RuntimeError(f"场景三退出码 {proc.returncode}，查看运行日志")
        text = (work / "scenario.log").read_text().splitlines()
        rows = list(csv.DictReader(line for line in text if line.startswith(("exp,", "synth,"))))
        if len(rows) != 1:
            raise RuntimeError("场景三应产生一行结果")
        row = rows[0]
        events = dict(line.split() for line in (group / "memory.events").read_text().splitlines())
        row.update(
            oom=int(events["oom_kill"]),
            throughput=round(60 * int(row["n_done"]) / float(row["makespan_s"]), 3),
            cpu_pct=cpu,
            rss_mb=rss,
            enforcer=actual,
            run_log=str(work),
        )
        if (args.scx_params is not None or args.scx_loader is not None) and int(row["success"]) == 1:
            row["p95_latency_ms"] = agent_p95(work / "data" / "tianshu.db", int(row["n_done"]))
        if args.preset == "e1":
            row.update(collect_timings(work / "data" / "tianshu.db", timing_dir, int(row["n_done"])))
        return row


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--preset", required=True, choices=("e1", "e8", "smoke"))
    parser.add_argument("--order", required=True, choices=("fifo", "critical_path"))
    parser.add_argument("--admission", required=True, choices=("off", "on"))
    parser.add_argument("--enforcer", required=True, choices=("noop", "cgroup", "sched_ext"))
    parser.add_argument("--memory-mib", required=True, type=int)
    parser.add_argument("--n-agents", required=True, type=int)
    parser.add_argument("--seed", required=True, type=int)
    parser.add_argument("--timeout", type=int, default=300, help="场景三任务完成期限（秒）")
    parser.add_argument("--scx-params", type=decode_policy, help="三队列参数 JSON")
    parser.add_argument("--scx-loader", type=lambda path: Path(path).resolve(strict=True), help="本地构建的加载器")
    args = parser.parse_args(argv)
    if (args.scx_params is not None or args.scx_loader is not None) and args.enforcer != "sched_ext":
        parser.error("自定义加载器或参数需要 --enforcer sched_ext")
    if args.timeout <= 0:
        parser.error("--timeout 必须大于 0")
    return args


def main():
    args = parse_args()

    def interrupt(_signum, _frame):
        raise InterruptedError("实验收到终止信号")

    signal.signal(signal.SIGTERM, interrupt)
    try:
        print(json.dumps(run(args), ensure_ascii=False))
    except (OSError, RuntimeError, ValueError, KeyError) as err:
        print(err, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
