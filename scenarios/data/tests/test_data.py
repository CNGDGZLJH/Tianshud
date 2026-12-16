"""场景二的数据、任务和判分的测试。"""

import hashlib
import json
import sys
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
DATA = HERE.parent
sys.path.insert(0, str(DATA))

import gen_scripts  # noqa: E402
from check import check_report, numbers  # noqa: E402
from roles import MAX_SUBS, MIN_SUBS, ROLE_PROMPTS, ROLE_TOOLS, parse_subquestions  # noqa: E402

TASKS = sorted(p.name for p in (DATA / "tasks").iterdir())


def test_generated_files_up_to_date():
    assert gen_scripts.main(["--check"]) == 0


def test_dataset_is_the_published_one():
    """数据文件和说明里写的 MD5 一致（来源可查、没有改过）。"""
    csv = (DATA / "datasets" / "penguins.csv").read_bytes()
    desc = (DATA / "datasets" / "penguins.md").read_text(encoding="utf-8")
    assert hashlib.md5(csv).hexdigest() in desc


@pytest.mark.parametrize("tid", TASKS)
def test_task_shape(tid):
    task = json.loads((DATA / "tasks" / tid / "task.json").read_text(encoding="utf-8"))
    assert task["id"] == tid
    assert MIN_SUBS <= len(task["subquestions"]) <= MAX_SUBS
    assert {e["sub"] for e in task["expected"]} == set(range(1, len(task["subquestions"]) + 1))


def test_check_report():
    exp = [{"sub": 1, "label": "a", "value": 3700.66}, {"sub": 2, "label": "b", "value": -0.47}]
    assert check_report("Adelie 平均 3,700.66 克，相关系数 -0.47。", exp) == (True, [])
    assert check_report("约 3700.7 克，相关系数 -0.47", exp)[0]  # 少一位小数也算对
    ok, missing = check_report("约 3700 克", exp)
    assert not ok and [m["label"] for m in missing] == ["a", "b"]
    assert numbers("2007 年 1,234 只，均值 -1.5") == [2007, 1234, -1.5]


def test_parse_subquestions():
    assert parse_subquestions('["甲？", "乙？", "丙？"]') == ["甲？", "乙？", "丙？"]
    assert parse_subquestions('好的：\n```json\n["甲", "乙"]\n```') == ["甲", "乙"]
    assert parse_subquestions("1. 甲\n2、乙\n- 丙\n") == ["甲", "乙", "丙"]
    # 模型回对象数组时取文字，不把字典原样交给 Analyst
    assert parse_subquestions('[{"question": "甲？"}, {"id": 2, "sub": "乙？"}, {"k": "丙"}]') == ["甲？", "乙？", "丙"]
    assert len(parse_subquestions(json.dumps([str(i) for i in range(9)]))) == MAX_SUBS
    assert parse_subquestions("") == []


def test_role_markers():
    for role, prompt in ROLE_PROMPTS.items():
        assert prompt.startswith(f"【角色：{role}】")


def test_roles_reading_files_can_page_in():
    """会拿到大段工具结果的角色要能用 ctx_read：换出后存根让模型用它按行读（6.5 节；12.16 E2 data-002）。"""
    for role, tools in ROLE_TOOLS.items():
        if {"read_file", "bash"} & set(tools):
            assert "ctx_read" in tools, role
