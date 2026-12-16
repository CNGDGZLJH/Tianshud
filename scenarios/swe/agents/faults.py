"""场景一的故障注入（实验 E4）：天枢版（common.think）和 B0（scenarios/b0/agent.py 的 Agent.think）共用。

故障计划按（种子，任务，角色）抽：每个角色以概率 p 注入一次故障，种类按场景三同样的比例抽
（crash 50%、oom 30%、hang 20%，gen.Config.fault_mix），触发点是这个角色第几次调用模型之前（call）。
触发点只在各角色最少会调用的次数以内抽（MIN_CALLS，按模拟服务剧本 tools/scripts/swe_*.json 每条规则的回复数取最小），
保证每个计划好的故障都会触发。注入本身直接用场景三 agent.py 的 fault_due、inject：
同一个角色只在第一次运行时注入（计数文件放在计划文件旁边，进程重启后沿用），crash 退出码 3，
oom 一块 64 MB 地申请直到被杀，hang 睡 hang_s 秒。

计划文件的路径放在环境变量 TIANSHU_SWE_FAULTS 里；没有这个变量时什么都不做（平时跑场景一不受影响）。
天枢版由 tianshud 启动 Agent，变量从 tianshud 的环境继承；B0 由驱动直接设给应用进程。

负责人：安南。
"""

from __future__ import annotations

import importlib.util
import json
import os
import random
from collections import Counter
from pathlib import Path

ENV = "TIANSHU_SWE_FAULTS"
ROLES = ("planner", "coder", "tester", "reviewer")
# 每个角色一次任务里最少调用几次模型（剧本里每条规则的回复数的最小值；test_e4.py 核对）
MIN_CALLS = {"planner": 3, "coder": 3, "tester": 2, "reviewer": 1}
DEFAULT_MIX = {"crash": 0.5, "oom": 0.3, "hang": 0.2}  # 和 scenarios/synth/gen.py 的 Config.fault_mix 一样
# hang_s、fault_repeat 和 gen.Config 的默认值一样。oom_mb 比场景三小：场景一的任务不带 demand.mem，
# 天枢一侧的 Agent 没有 memory.max，两边的 oom 故障都是申请到 oom_mb 后按崩溃退出（内核 OOM 杀进程的路径由场景三覆盖）；
# 20 个任务一起跑，几个 oom 同时申请 2 GB 会撑爆 12 GB 的虚拟机，所以只申请 512 MB。
DEFAULT_CFG = {"oom_mb": 512, "hang_s": 600.0, "fault_repeat": 1}

_HERE = Path(__file__).resolve().parent
_synth = None
_plan: dict | None = None
_calls: Counter = Counter()
_bound = {"role": "", "task": ""}


def synth_agent():
    """按路径加载场景三的 agent.py（模块名 agent 和 B0 的 b0.agent 会撞，不能直接 import）。"""
    global _synth
    if _synth is None:
        spec = importlib.util.spec_from_file_location("synth_agent_for_faults", _HERE.parents[1] / "synth" / "agent.py")
        _synth = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(_synth)
    return _synth


def pick(rng: random.Random, mix: dict) -> str:
    """和 gen.pick 一样：键按字母序遍历。"""
    keys = sorted(k for k, v in mix.items() if v > 0)
    x = rng.random() * sum(mix[k] for k in keys)
    for k in keys:
        x -= mix[k]
        if x < 0:
            return k
    return keys[-1]


def make_plan(tasks: list[str], seed: int, prob: float, mix: dict | None = None) -> dict:
    """生成故障计划。只由任务列表、种子和概率决定；同一种子下概率高的计划包含概率低的（同一串随机数）。"""
    rng = random.Random(f"tianshu-swe-faults/{seed}")
    faults = {}
    for task in sorted(tasks):
        for role in ROLES:
            x, kind_rng, call = rng.random(), random.Random(rng.random()), rng.randrange(MIN_CALLS[role])
            if x < prob:
                faults[f"{task}/{role}"] = {"kind": pick(kind_rng, mix or DEFAULT_MIX), "step": call}
    return {"seed": seed, "prob": prob, "config": dict(DEFAULT_CFG), "faults": faults}


def write_plan(plan: dict, path: Path) -> None:
    path.write_text(json.dumps(plan, ensure_ascii=False, sort_keys=True, indent=1) + "\n", encoding="utf-8")


def fired(plan_path: Path) -> list[str]:
    """已经触发过的故障（"任务/角色"）。"""
    plan = json.loads(plan_path.read_text(encoding="utf-8"))
    out = []
    for key in plan["faults"]:
        if (plan_path.parent / f".synth-fault-{mark_id(key)}").exists():
            out.append(key)
    return sorted(out)


def mark_id(key: str) -> str:
    return key.replace("/", "--")


def bind(role: str, task: str) -> None:
    """天枢版每个 Agent 进程只扮演一个角色：知道自己的角色和任务后登记一下，think 里就不用再传。"""
    _bound["role"], _bound["task"] = role, task


def before_llm(role: str = "", task: str = "") -> None:
    """每次调用模型之前调用。轮到计划里的故障就注入（crash、oom 不返回，hang 卡住）。"""
    global _plan
    path = os.environ.get(ENV)
    if not path:
        return
    role, task = role or _bound["role"], task or _bound["task"]
    if not role or not task:
        return
    if _plan is None:
        _plan = json.loads(Path(path).read_text(encoding="utf-8"))
    key = f"{task}/{role}"
    k = _calls[key]
    _calls[key] += 1
    f = _plan["faults"].get(key)
    if f is None or f["step"] != k:
        return
    sa = synth_agent()
    if sa.fault_due(mark_id(key), _plan["config"], Path(path).parent):
        sa.inject(f, _plan["config"])
