"""bench/e4_swe.py：E4 容错实验在场景一（多 Agent 修 bug）上的一次运行。由 bench/e4.py --scenario swe 调用。

一次运行 = 场景一的全部正式任务（scenarios/swe/tasks 下除 example-001 以外，20 个）一起跑一遍，模拟服务加载
tools/scripts/swe_*.json 剧本。故障按 scenarios/swe/agents/faults.py 的计划注入：每个任务的每个角色以概率 p
注入一次故障（crash、oom、hang，比例同场景三），触发点是这个角色第几次调用模型之前。三档：

  tianshu  起独立的 tianshud，20 个任务各用 scenarios/swe/run.py 提交（并发），故障计划经 tianshud 的环境传给 Agent；
  b0       每个任务起一个 scenarios/b0/swe.py 进程（LangGraph，四个角色在同一进程里），进程死了就结束；
  b0r      同上，进程异常退出后把整个任务从头重跑（重新准备库，已经触发过的故障不再触发），最多 --retries 次。
           场景一 B0 的 Agent 历史在 Python 对象里，不在图的状态里，没法从检查点接着跑，所以是整体重跑。

每个任务最多等 --timeout 秒（默认 180），之后在库外跑隐藏测试判定成败（和场景一平时一样）。
输出一行 CSV（COLS）：
    success_rate   隐藏测试通过的任务数 / 任务数
    completed      流程走完的任务数（天枢：任务 DONE；B0：图正常结束），超时、崩溃没走完的不算
    faults/fired   计划的故障数 / 实际触发的故障数
    faulted_tasks  至少触发了一个故障的任务数；recovered 是其中隐藏测试通过的
    blast_radius   没触发任何故障、隐藏测试却没过的任务数（故障扩散到别的任务；目标 0）
    restarts       天枢：监督者重启 Agent 的次数；b0r：整体重跑的次数
    recovery_s     天枢：Agent 从 →FAILED 到被重启成 READY 的秒数；b0r：进程退出到重新拉起的秒数
    collateral     天枢：没被注入故障却转过 FAILED 的 Agent 数
每个任务的明细打在标准错误上（bench/run.py 存进 logs/）。负责人：安南。
"""

from __future__ import annotations

import csv
import importlib.util
import io
import json
import os
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
SWE = REPO / "scenarios" / "swe"
for p in (REPO / "sdk" / "python", SWE / "agents", SWE, REPO / "bench"):
    if str(p) not in sys.path:
        sys.path.insert(0, str(p))

import e4  # noqa: E402
import faults  # noqa: E402
from collect import COLUMNS  # noqa: E402
from validate import run_hidden_test  # noqa: E402

import tianshu  # noqa: E402

_spec = importlib.util.spec_from_file_location("swe_run_for_e4", SWE / "run.py")
swe_run = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(swe_run)

SCRIPTS = [f"tools/scripts/swe_{r}.json" for r in faults.ROLES]
EXTRA = [
    "n_tasks",
    "n_success",
    "completed",
    "faults",
    "fired",
    "faulted_tasks",
    "fault_prob",
    "success_rate",
    "blast_radius",
    "recovered",
    "recovery_s_mean",
    "recovery_s_max",
    "collateral",
    "n_timeout",
]
COLS = COLUMNS + EXTRA


def all_tasks() -> list[str]:
    return sorted(p.name for p in (SWE / "tasks").iterdir() if p.is_dir() and p.name != "example-001")


def task_of(run_id: str) -> str:
    """run.py 的任务 ID 是 swe-<任务>-<随机>。"""
    return run_id[len("swe-") :].rsplit("-", 1)[0]


# ---------------------------------------------------------------- 天枢


def run_tianshu(a, tasks: list[str], out: Path, plan_path: Path) -> list[dict]:
    procs: list[subprocess.Popen] = []
    try:
        port = e4.start_mock(out, procs, SCRIPTS)
        sock, env = e4.start_daemon(
            out, port, procs, {faults.ENV: str(plan_path)}, workroot=out / "work", hang_timeout=a.hang_timeout
        )
        runners = {}
        for t in tasks:
            argv = [sys.executable, "scenarios/swe/run.py", "--task", t, "--sock", sock, "--timeout", str(a.timeout)]
            argv += ["--workroot", str(out / "work"), "--header"]
            runners[t] = subprocess.Popen(argv, cwd=REPO, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        rows = {}
        for t, p in runners.items():
            so, se = p.communicate(timeout=a.timeout + 300)
            if p.returncode != 0:
                raise RuntimeError(f"swe/run.py {t} 失败：{se.decode()[-2000:]}")
            rows[t] = next(csv.DictReader(io.StringIO(so.decode())))
        client = tianshu.Client(sock, agent_id="")
        states = {
            task_of(x["id"]): x.get("state", "")
            for x in client.request("GET", "/v1/tasks") or []
            if x["id"].startswith("swe-") and not x.get("parent")
        }
        agents = client.request("GET", "/v1/agents") or []
        fired = set(faults.fired(plan_path))
        per: dict[str, dict] = {t: {"rec": [], "collateral": 0, "restarts": 0} for t in tasks}
        for ag in agents:
            tid = ag.get("task_id") or ""
            if not tid.startswith("swe-"):
                continue
            t = task_of(tid)
            if t not in per:
                continue
            trans = client.request("GET", f"/v1/agents/{ag['id']}/transitions") or []
            key = f"{t}/{ag.get('role')}"
            per[t]["restarts"] += int(ag.get("restarts") or 0)
            if key in fired:
                per[t]["rec"] += e4.recovery_times(trans)
            else:
                per[t]["collateral"] += any(x["To"] == "FAILED" for x in trans)
        out_rows = []
        for t in tasks:
            out_rows.append(
                {
                    "task": t,
                    "success": int(rows[t]["success"]),
                    "completed": int(states.get(t) == "DONE"),
                    # run.py 等满 --timeout 还没结束就把整棵 Agent 树 kill 掉，任务因此记成 FAILED
                    "timeout": int(states.get(t) != "DONE" and float(rows[t]["makespan_s"]) >= a.timeout - 1),
                    "restarts": per[t]["restarts"],
                    "rec": per[t]["rec"],
                    "collateral": per[t]["collateral"],
                    "oom": int(rows[t].get("oom") or 0),
                    "state": states.get(t, ""),
                }
            )
        return out_rows
    finally:
        e4.stop_all(procs)


# ---------------------------------------------------------------- B0


def run_b0_task(a, t: str, out: Path, plan_path: Path, base_url: str, result: dict) -> None:
    """一个任务：准备库，跑 B0 应用进程；b0r 时进程异常退出就重新准备库、从头再跑。最后跑隐藏测试。"""
    task = json.loads((SWE / "tasks" / t / "task.json").read_text(encoding="utf-8"))
    tdir = out / "work" / t
    repo = tdir / "repo"
    deadline = time.monotonic() + a.timeout
    env = {**os.environ, faults.ENV: str(plan_path)}
    retries = a.retries if a.arm == "b0r" else 0
    attempt, rec, completed, timed_out, logs = 0, [], 0, 0, []
    died_at = None
    while True:
        if repo.exists():
            shutil.rmtree(repo)
        tdir.mkdir(parents=True, exist_ok=True)
        swe_run.prepare(task, repo)
        left = deadline - time.monotonic()
        argv = [sys.executable, "scenarios/b0/swe.py", "--task", t, "--repo", str(repo), "--backend", "mock"]
        argv += ["--base-url", base_url, "--timeout", f"{max(1.0, left):.1f}", "--workroot", str(tdir / "tmp")]
        p = subprocess.Popen(
            argv, cwd=REPO, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True
        )
        if died_at is not None:
            rec.append(time.monotonic() - died_at)  # 进程退出到重新准备好库、拉起新进程
        try:
            so, se = p.communicate(timeout=max(1.0, left))
        except subprocess.TimeoutExpired:
            os.killpg(p.pid, signal.SIGKILL)
            so, se = p.communicate()
            timed_out = 1
            logs.append(f"第 {attempt} 次：超时")
            break
        died_at = time.monotonic()
        err = se.decode(errors="replace")
        if p.returncode == 0:
            completed = int("没有跑完" not in err)
            timed_out = int("任务时间已用完" in err)
            logs.append(f"第 {attempt} 次：正常结束{'' if completed else '（没有跑完：' + err.strip()[-200:] + '）'}")
            break
        logs.append(f"第 {attempt} 次：进程退出码 {p.returncode}")
        if attempt >= retries or time.monotonic() >= deadline:
            break
        attempt += 1
    hidden = tdir / "hidden" / task["hidden_test"]
    hidden.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(SWE / "tasks" / t / task["hidden_test"], hidden)
    ok = run_hidden_test(repo, hidden, task["timeout_s"])
    result.update(
        {
            "task": t,
            "success": int(ok),
            "completed": completed,
            "timeout": timed_out,
            "restarts": attempt,
            "rec": rec,
            "collateral": 0,
            "oom": 0,
            "state": "; ".join(logs),
        }
    )


def run_b0(a, tasks: list[str], out: Path, plan_path: Path) -> list[dict]:
    procs: list[subprocess.Popen] = []
    try:
        port = e4.start_mock(out, procs, SCRIPTS)
        base_url = f"http://127.0.0.1:{port}/v1"
        results = {t: {} for t in tasks}
        threads = [
            threading.Thread(target=run_b0_task, args=(a, t, out, plan_path, base_url, results[t])) for t in tasks
        ]
        for th in threads:
            th.start()
        for th in threads:
            th.join()
        return [results[t] for t in tasks]
    finally:
        e4.stop_all(procs)


# ---------------------------------------------------------------- 汇总


def summarize(a, tasks: list[str], per: list[dict], plan: dict, fired: list[str], makespan: float) -> dict:
    faulted_tasks = {k.split("/", 1)[0] for k in fired}
    rec = [x for r in per for x in r["rec"]]
    n_success = sum(r["success"] for r in per)
    return {
        "exp": "E4",
        "config": a.config or f"{a.arm}-swe-p{a.fault_prob:g}",
        "scenario": "swe",
        "seed": a.seed,
        "run": a.run,
        "makespan_s": f"{makespan:.2f}",
        "tokens_prompt": "",
        "tokens_cached": "",
        "tokens_output": "",
        "cost_cny": "",
        "success": int(n_success == len(tasks)),
        "oom": sum(r["oom"] for r in per),
        "restarts": sum(r["restarts"] for r in per),
        "p95_latency_ms": "",
        "n_tasks": len(tasks),
        "n_success": n_success,
        "completed": sum(r["completed"] for r in per),
        "faults": len(plan["faults"]),
        "fired": len(fired),
        "faulted_tasks": len(faulted_tasks),
        "fault_prob": a.fault_prob,
        "success_rate": f"{n_success / len(tasks):.3f}",
        "blast_radius": sum(1 for r in per if r["task"] not in faulted_tasks and not r["success"]),
        "recovered": sum(1 for r in per if r["task"] in faulted_tasks and r["success"]),
        "recovery_s_mean": f"{statistics.mean(rec):.3f}" if rec else "",
        "recovery_s_max": f"{max(rec):.3f}" if rec else "",
        "collateral": sum(r["collateral"] for r in per),
        "n_timeout": sum(r["timeout"] for r in per),
    }


def run(a) -> dict:
    tasks = all_tasks()
    if getattr(a, "tasks", ""):
        tasks = [t for t in a.tasks.split(",") if t]
    a.timeout = a.timeout or 180
    out = Path(tempfile.mkdtemp(prefix=f"tianshu-e4-swe-{a.arm}-", dir="/var/tmp"))
    try:
        fdir = out / "faults"
        fdir.mkdir()
        plan = faults.make_plan(tasks, a.seed, a.fault_prob)
        plan_path = fdir / "plan.json"
        faults.write_plan(plan, plan_path)
        t0 = time.monotonic()
        per = run_tianshu(a, tasks, out, plan_path) if a.arm == "tianshu" else run_b0(a, tasks, out, plan_path)
        makespan = time.monotonic() - t0
        fired = faults.fired(plan_path)
        for r in per:
            mine = sorted(
                f"{k.split('/', 1)[1]}:{plan['faults'][k]['kind']}@{plan['faults'][k]['step']}"
                for k in fired
                if k.startswith(r["task"] + "/")
            )
            print(
                f"{r['task']}\t故障={','.join(mine) or '-'}\t隐藏测试={'过' if r['success'] else '没过'}"
                f"\t走完={r['completed']}\t重启={r['restarts']}\t{r['state']}",
                file=sys.stderr,
            )
        return summarize(a, tasks, per, plan, fired, makespan)
    finally:
        if a.keep:
            print(f"记录目录 {out}", file=sys.stderr)
        else:
            shutil.rmtree(out, ignore_errors=True)
