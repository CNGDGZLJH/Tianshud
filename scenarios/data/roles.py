"""场景二（并行数据分析，规划书 9.1.2 节）三个角色共用的说明和常量。

天枢版和 B0（LangGraph 版，scenarios/b0）都从这里取角色说明和工具表，保证两边的提示词一字不差
（9.2 节：对照组必须用同样的提示词、同样的工具）。这里只用标准库，不依赖 SDK。

协作流程：
    Coordinator ──拆成 3 到 5 个子问题──▶ Analyst × N（并行，各自写 Python 算）──结论──▶ Reporter ──报告
数据说明（datasets/<数据集>.md）是所有角色共用的一大段相同内容，天枢版作为共享段只存一份，B0 每个 Agent 各复制一份。

负责人：安南。
"""

from __future__ import annotations

import json
import re

ROLES = ("coordinator", "analyst", "reporter")

# 「【角色：…】」也是模拟服务剧本按角色挑回复用的标记。
ROLE_PROMPTS = {
    "coordinator": (
        "【角色：coordinator】你是数据分析小组的 Coordinator。读分析问题和数据说明，"
        "把问题拆成 3 到 5 个可以独立回答、互不依赖的子问题，交给几位 Analyst 并行计算。"
        "只回复一个 JSON 数组，每个元素是一个子问题（字符串），不要写别的。"
    ),
    "analyst": (
        "【角色：analyst】你是数据分析小组的 Analyst。只负责分给你的那一个子问题："
        "用 bash 运行 Python（只用标准库）读数据文件并计算，必要时先用 read_file 看文件。"
        "bash 的命令照这个格式写：第一行是 python3 - <<'EOF'，中间是完整的多行 Python 程序，"
        "最后一行只有 EOF 三个字母（前后不加引号和空格），例如\n"
        "python3 - <<'EOF'\nimport csv\nrows = list(csv.DictReader(open('文件名.csv')))\nprint(len(rows))\nEOF\n"
        "不要把带 for、if 的代码挤进 python3 -c 的一行里。命令出错时看报错改写，不要原样重试。"
        "算完后用几句话写出结论，每个数字都写清楚对应什么，保留两位小数。"
    ),
    "reporter": (
        "【角色：reporter】你是数据分析小组的 Reporter。把各位 Analyst 的结论汇总成一份简短的分析报告，"
        "回答最初的分析问题。保留 Analyst 给出的全部数字，不要改动或重新估算。"
    ),
}

ROLE_TOOLS = {
    "coordinator": [],
    # ctx_read：换出打开时，read_file 读整份 CSV（约 15 KB）会被换成存根，存根让模型用 ctx_read 按行读；
    # 工具表里没有它，模型看不到数据，就把代码当正文回答（12.16 查 E2 data-002）。和场景一的 Coder 一样，两边都声明
    "analyst": ["read_file", "bash", "ctx_read"],
    "reporter": [],
}

MAX_STEPS = 20  # 一次思考里最多调用几次模型
# 护栏（12.11，天枢版和 B0 一字不差，tests 里核对）：模型把上一次失败的工具调用原样再发一次时不执行，
# 改为提示它换写法。真模型下常见 f-string 里写了真换行、同一条报错重发十几次，一次失控就让 E2 的
# token 翻几倍、掩盖机制本身的差别（docs/notes/2026-12-11-E2-token差.md）。8B 模型在 temperature 0 下常常
# 不理提示、照样重发，所以连续拦下 MAX_REPEATS 次就按步数用完结束这次思考。
MAX_REPEATS = 2
REPEAT_HINT = (
    "你这次的工具调用和上一次完全相同，上一次已经失败，这次没有执行。请先看上面的报错，换一种写法再调用"
    "（例如命令里 Python 字符串中的换行要写成 \\n 转义，不要直接换行）。"
)
# 步数用完时 Analyst 交给 Reporter 的结论（两边一样）：不崩溃、不让后面的角色空等
NO_RESULT = "没有算出结果：连续调用模型 {} 次仍没有结束。"
MIN_SUBS, MAX_SUBS = 3, 5  # 子问题个数（9.1.2 节：3 到 5 个 Analyst）


def task_tag(task_id: str) -> str:
    """任务标记，写进消息正文；模拟服务的剧本靠它区分任务。"""
    return f"【任务：{task_id}】"


def sub_tag(k: int) -> str:
    """子问题标记（从 1 开始）；剧本靠它区分同一任务里的几个 Analyst。"""
    return f"【子问题：{k}】"


def question_text(task: dict) -> str:
    """Coordinator 和 Reporter 看到的分析问题。天枢版（run.py）和 B0 都用它，两边一字不差。

    题面附上任务预设的子问题，作为「要回答的几个方面」（12.10 决定，docs/decisions.md）：评分按这些子问题的
    数字判，只给一句大问题时模型自己拆的子问题常常对不上，成功率量的是「拆得巧不巧」而不是算得对不对，
    E2 各档之间的差别会被这个噪声淹没。Coordinator 仍负责把这几个方面分派给 Analyst。
    """
    text = f"{task_tag(task['id'])}\n分析问题：{task['question']}"
    subs = task.get("subquestions") or []
    if subs:
        text += "\n需要回答的几个方面（每一项都要算出具体数字）：\n" + "\n".join(
            f"{k}. {s}" for k, s in enumerate(subs, 1)
        )
    return text


def _sub_text(x) -> str:
    """子问题数组的一个元素转成文字：对象取 question、sub、text 等键，没有就取第一个字符串值。"""
    if isinstance(x, dict):
        for k in ("question", "subquestion", "sub", "text", "content", "q"):
            if isinstance(x.get(k), str) and x[k].strip():
                return x[k].strip()
        return next((v.strip() for v in x.values() if isinstance(v, str) and v.strip()), "")
    return str(x).strip()


def parse_subquestions(text: str) -> list[str]:
    """从 Coordinator 的回复里取子问题列表。

    首选 JSON 数组（可以包在 ```json 代码块里，前后有别的字也行）；不是 JSON 时退回按行拆，
    去掉行首的编号和项目符号。最多取 MAX_SUBS 个。数组元素是对象时（模型常回
    `[{"question": "…"}]`）取其中的文字，不把字典原样转成字符串交给 Analyst（12.11 发现）。
    """
    m = re.search(r"\[.*\]", text, re.S)
    if m:
        try:
            arr = json.loads(m.group(0))
            subs = [s for s in (_sub_text(x) for x in arr) if s]
            if subs:
                return subs[:MAX_SUBS]
        except ValueError:
            pass
    lines = [re.sub(r"^\s*(?:[-*•]|\d+[.、)）])\s*", "", ln).strip() for ln in text.splitlines()]
    return [ln for ln in lines if ln][:MAX_SUBS]
