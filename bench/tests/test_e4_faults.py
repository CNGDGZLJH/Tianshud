"""场景一的故障注入（scenarios/swe/agents/faults.py，实验 E4）：计划可复现、触发点都能触发、每个故障只注入一次。"""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scenarios" / "swe" / "agents"))

import faults  # noqa: E402

TASKS = [f"t{i:02d}" for i in range(20)]


def test_plan_deterministic_and_nested():
    a = faults.make_plan(TASKS, 3, 0.1)
    assert a == faults.make_plan(TASKS, 3, 0.1)
    hi = faults.make_plan(TASKS, 3, 0.2)
    assert set(a["faults"]) <= set(hi["faults"])  # 同一种子下概率高的计划包含概率低的
    assert all(hi["faults"][k] == v for k, v in a["faults"].items())
    assert faults.make_plan(TASKS, 3, 0)["faults"] == {}
    assert len(faults.make_plan(TASKS, 3, 1)["faults"]) == len(TASKS) * len(faults.ROLES)


def test_plan_kinds_and_steps():
    plan = faults.make_plan([f"x{i}" for i in range(500)], 1, 1)
    kinds = [f["kind"] for f in plan["faults"].values()]
    for k, share in faults.DEFAULT_MIX.items():
        assert abs(kinds.count(k) / len(kinds) - share) < 0.05
    for key, f in plan["faults"].items():
        assert 0 <= f["step"] < faults.MIN_CALLS[key.split("/")[1]]


def test_min_calls_match_scripts():
    """触发点只在剧本保证会调用到的次数以内抽，否则计划里的故障可能不触发。"""
    for role in faults.ROLES:
        rules = json.loads((ROOT / "tools" / "scripts" / f"swe_{role}.json").read_text(encoding="utf-8"))["rules"]
        assert min(len(r["replies"]) for r in rules) == faults.MIN_CALLS[role]


def test_before_llm_fires_once_at_step(tmp_path, monkeypatch):
    plan = {
        "seed": 1,
        "prob": 1,
        "config": dict(faults.DEFAULT_CFG),
        "faults": {"t1/coder": {"kind": "crash", "step": 1}},
    }
    path = tmp_path / "plan.json"
    faults.write_plan(plan, path)
    hit = []
    sa = faults.synth_agent()
    monkeypatch.setattr(sa, "inject", lambda f, cfg: hit.append(f["kind"]))
    monkeypatch.setattr(faults, "_plan", None)
    monkeypatch.setattr(faults, "_calls", faults.Counter())
    monkeypatch.delenv(faults.ENV, raising=False)
    faults.before_llm("coder", "t1")  # 没有计划：什么都不做，也不计数
    monkeypatch.setenv(faults.ENV, str(path))
    faults.before_llm("coder", "t1")  # 第 0 次
    assert hit == []
    faults.before_llm("coder", "t1")  # 第 1 次：注入
    assert hit == ["crash"] and faults.fired(path) == ["t1/coder"]
    monkeypatch.setattr(faults, "_calls", faults.Counter())  # 进程重启：计数从头来，但已经注入过
    faults.before_llm("coder", "t1")
    faults.before_llm("coder", "t1")
    assert hit == ["crash"]
    faults.bind("tester", "t1")
    faults.before_llm()  # 绑定的角色没有计划：不注入
    assert hit == ["crash"]


@pytest.mark.parametrize("kind", ["crash", "oom", "hang"])
def test_config_shared_with_synth(kind):
    assert kind in faults.DEFAULT_MIX
    assert faults.DEFAULT_CFG["oom_mb"] < 1024 and faults.DEFAULT_CFG["fault_repeat"] == 1
