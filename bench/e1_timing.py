"""汇总 E1 的单调时钟样本。"""

import json
import math
import sqlite3
from contextlib import closing
from statistics import median


def collect_timings(db_path, timing_dir, expected_done):
    with closing(sqlite3.connect(db_path.as_uri() + "?mode=ro", uri=True)) as db:
        tasks = [json.loads(raw) for (raw,) in db.execute("SELECT json FROM tasks")]
    samples = {"queue": [], "llm": [], "tool": []}
    done = 0
    for task in tasks:
        agent = task.get("agent_id")
        queue = timing_dir / f"{agent}.queue"
        sampled = bool(agent) and queue.is_file()
        if sampled:
            elapsed_ns = int(queue.read_text(encoding="utf-8"))
            if elapsed_ns < 0:
                raise ValueError(f"任务 {task['id']} 的排队耗时为负")
            samples["queue"].append(elapsed_ns / 1_000_000)
        if task["state"] != "DONE":
            continue
        done += 1
        if not sampled:
            raise ValueError(f"任务 {task['id']} 缺少排队样本")
        trace = json.loads((timing_dir / f"{agent}.json").read_text(encoding="utf-8"))
        if not trace["steps"] or not task["id"].endswith("-" + trace["node"]):
            raise ValueError(f"任务 {task['id']} 的执行样本不匹配")
        for step in trace["steps"]:
            for phase in ("llm", "tool"):
                value = float(step[f"{phase}_ms"])
                if not math.isfinite(value) or value < 0:
                    raise ValueError(f"任务 {task['id']} 的 {phase} 耗时无效")
                samples[phase].append(value)
    if done != expected_done:
        raise ValueError(f"计时覆盖不符，请求完成 {expected_done}，数据库完成 {done}")
    result = {"timed_tasks": done}
    for phase, values in samples.items():
        values.sort()
        result[f"{phase}_samples"] = len(values)
        result[f"{phase}_sum_ms"] = round(sum(values), 3)
        result[f"{phase}_median_ms"] = round(median(values), 3) if values else ""
        result[f"{phase}_p95_ms"] = round(values[math.ceil(0.95 * len(values)) - 1], 3) if values else ""
    return result
