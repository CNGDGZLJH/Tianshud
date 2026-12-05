"""scenarios/data/gen_scripts.py：由 SPECS 生成场景二的任务（tasks/*/task.json）和模拟服务剧本。

每个任务是一个分析问题，预先拆好 3 到 5 个子问题，每个子问题配一段只用标准库的参考代码。
参考代码在数据集上真的跑一遍，输出「标签<TAB>数值」，数值就是判分用的标准答案，写进 task.json 的 expected。

剧本（tools/scripts/data_*.json）照场景一的写法，按角色、任务、子问题的标记挑回复：
  Coordinator 回复子问题的 JSON 数组；Analyst 先用 bash 跑参考代码，再给出带数字的结论；
  Reporter 把全部数字写进报告。用模拟服务跑时 Analyst 的 bash 是真的执行，所以数据、工具、判分都走真的一遍。

用法：python3 scenarios/data/gen_scripts.py           重新生成
      python3 scenarios/data/gen_scripts.py --check   只检查生成物是否最新（测试里用）
负责人：安南。
"""

# ruff: noqa: E501  # SPECS 里的参考代码整行写，和剧本里 Analyst 执行的代码逐字对得上

from __future__ import annotations

import argparse
import json
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))

from roles import ROLE_PROMPTS, sub_tag, task_tag  # noqa: E402

TIMEOUT_S = 600

# 参考代码的公共开头：读数据、去缺失的小工具。Analyst 剧本里的代码就是 PRE + 各自的计算。
PRE = """import csv
import statistics as st
rows = list(csv.DictReader(open("penguins.csv", encoding="utf-8")))
SPECIES = ["Adelie", "Chinstrap", "Gentoo"]
def num(col, rs=None):
    return [float(r[col]) for r in (rows if rs is None else rs) if r[col] != "NA"]
def pairs(a, b, rs=None):
    ok = [r for r in (rows if rs is None else rs) if r[a] != "NA" and r[b] != "NA"]
    return [float(r[a]) for r in ok], [float(r[b]) for r in ok]
"""

SPECS = {
    "data-001": {
        "question": "三种企鹅（Adelie、Chinstrap、Gentoo）的体型有什么差别？哪一种最大？",
        "subs": [
            (
                "每个物种的平均体重（克）是多少？",
                "for s in SPECIES:\n    print(f\"{s} 平均体重（克）\\t{st.mean(num('body_mass_g', [r for r in rows if r['species'] == s])):.2f}\")",
            ),
            (
                "每个物种的平均鳍长（毫米）是多少？",
                "for s in SPECIES:\n    print(f\"{s} 平均鳍长（毫米）\\t{st.mean(num('flipper_length_mm', [r for r in rows if r['species'] == s])):.2f}\")",
            ),
            (
                "每个物种的平均喙长和平均喙深（毫米）各是多少？",
                "for s in SPECIES:\n    rs = [r for r in rows if r['species'] == s]\n"
                "    print(f\"{s} 平均喙长（毫米）\\t{st.mean(num('bill_length_mm', rs)):.2f}\")\n"
                "    print(f\"{s} 平均喙深（毫米）\\t{st.mean(num('bill_depth_mm', rs)):.2f}\")",
            ),
        ],
    },
    "data-002": {
        "question": "三座岛上的企鹅分布有什么特点？",
        "subs": [
            (
                "每座岛上一共记录了多少只企鹅？",
                'for i in ["Biscoe", "Dream", "Torgersen"]:\n    print(f"{i} 记录数\\t{sum(r[\'island\'] == i for r in rows)}")',
            ),
            (
                "每座岛上各有几个物种出现？",
                'for i in ["Biscoe", "Dream", "Torgersen"]:\n'
                "    print(f\"{i} 物种数\\t{len({r['species'] for r in rows if r['island'] == i})}\")",
            ),
            (
                "Adelie 企鹅在每座岛上的平均体重（克）是多少？",
                'for i in ["Biscoe", "Dream", "Torgersen"]:\n'
                "    rs = [r for r in rows if r['island'] == i and r['species'] == 'Adelie']\n"
                "    print(f\"{i} 的 Adelie 平均体重（克）\\t{st.mean(num('body_mass_g', rs)):.2f}\")",
            ),
        ],
    },
    "data-003": {
        "question": "雄性和雌性企鹅的体重差异有多大？",
        "subs": [
            (
                "全部企鹅中雄性、雌性的平均体重（克）各是多少？",
                'for x in ["male", "female"]:\n'
                "    print(f\"{x} 平均体重（克）\\t{st.mean(num('body_mass_g', [r for r in rows if r['sex'] == x])):.2f}\")",
            ),
            (
                "每个物种里雄性比雌性平均重多少克？",
                "for s in SPECIES:\n"
                "    m = st.mean(num('body_mass_g', [r for r in rows if r['species'] == s and r['sex'] == 'male']))\n"
                "    f = st.mean(num('body_mass_g', [r for r in rows if r['species'] == s and r['sex'] == 'female']))\n"
                '    print(f"{s} 雄性比雌性重（克）\\t{m - f:.2f}")',
            ),
            (
                "性别缺失（NA）的记录有多少条？",
                "print(f\"性别缺失的记录数\\t{sum(r['sex'] == 'NA' for r in rows)}\")",
            ),
            (
                "体重最重的那只企鹅是什么物种、性别，体重多少克？",
                "r = max((r for r in rows if r['body_mass_g'] != 'NA'), key=lambda r: float(r['body_mass_g']))\n"
                "print(f\"最重的是 {r['species']} {r['sex']}，体重（克）\\t{float(r['body_mass_g']):.2f}\")",
            ),
        ],
    },
    "data-004": {
        "question": "2007 到 2009 年三年的观测数据有什么变化？",
        "subs": [
            (
                "每年记录了多少只企鹅？",
                'for y in ["2007", "2008", "2009"]:\n    print(f"{y} 年记录数\\t{sum(r[\'year\'] == y for r in rows)}")',
            ),
            (
                "每年企鹅的平均体重（克）是多少？",
                'for y in ["2007", "2008", "2009"]:\n'
                "    print(f\"{y} 年平均体重（克）\\t{st.mean(num('body_mass_g', [r for r in rows if r['year'] == y])):.2f}\")",
            ),
            (
                "每年记录的 Gentoo 企鹅各有多少只？",
                'for y in ["2007", "2008", "2009"]:\n'
                "    n = sum(r['year'] == y and r['species'] == 'Gentoo' for r in rows)\n    print(f\"{y} 年 Gentoo 记录数\\t{n}\")",
            ),
        ],
    },
    "data-005": {
        "question": "喙的形状和体重有什么关系？",
        "subs": [
            (
                "全部企鹅的喙长与体重的皮尔逊相关系数是多少？",
                "print(f\"喙长与体重的相关系数\\t{st.correlation(*pairs('bill_length_mm', 'body_mass_g')):.2f}\")",
            ),
            (
                "全部企鹅的喙深与体重的皮尔逊相关系数是多少？",
                "print(f\"喙深与体重的相关系数\\t{st.correlation(*pairs('bill_depth_mm', 'body_mass_g')):.2f}\")",
            ),
            (
                "每个物种内部，喙深与体重的皮尔逊相关系数各是多少？",
                "for s in SPECIES:\n    rs = [r for r in rows if r['species'] == s]\n"
                "    print(f\"{s} 内喙深与体重的相关系数\\t{st.correlation(*pairs('bill_depth_mm', 'body_mass_g', rs)):.2f}\")",
            ),
            (
                "每个物种的喙长与喙深之比（喙长 / 喙深）平均是多少？",
                "for s in SPECIES:\n    a, b = pairs('bill_length_mm', 'bill_depth_mm', [r for r in rows if r['species'] == s])\n"
                '    print(f"{s} 喙长与喙深之比的平均\\t{st.mean(x / y for x, y in zip(a, b)):.2f}")',
            ),
        ],
    },
}


def run_reference(code: str, csv_path: Path) -> list[tuple[str, str]]:
    """在临时目录里跑一段参考代码，返回 [(标签, 数值字符串)]。"""
    with tempfile.TemporaryDirectory() as d:
        shutil.copy(csv_path, Path(d) / "penguins.csv")
        r = subprocess.run(
            [sys.executable, "-I", "-c", PRE + code], cwd=d, capture_output=True, text=True, timeout=60, check=True
        )
    out = []
    for line in r.stdout.splitlines():
        label, value = line.split("\t")
        out.append((label, value))
    return out


def conclusion(results: list[tuple[str, str]]) -> str:
    return "结论：" + "；".join(f"{label}为 {value}" for label, value in results) + "。"


def build() -> dict[Path, str]:
    """返回 {路径: 内容}：全部 task.json 和三份剧本。"""
    files: dict[Path, str] = {}
    rules = {r: [] for r in ROLE_PROMPTS}
    csv_path = HERE / "datasets" / "penguins.csv"
    for tid, spec in SPECS.items():
        tag = task_tag(tid)
        subs = [text for text, _ in spec["subs"]]
        expected, analyst_texts = [], []
        for k, (_, code) in enumerate(spec["subs"], 1):
            res = run_reference(code, csv_path)
            expected += [{"sub": k, "label": label, "value": float(value)} for label, value in res]
            text = conclusion(res)
            analyst_texts.append(text)
            rules["analyst"].append(
                {
                    "when": ["【角色：analyst】", tag, sub_tag(k)],
                    "replies": [{"tool": "bash", "args": {"cmd": f"python3 - <<'EOF'\n{PRE}{code}\nEOF"}}, text],
                }
            )
        rules["coordinator"].append(
            {"when": ["【角色：coordinator】", tag], "replies": [json.dumps(subs, ensure_ascii=False)]}
        )
        report = f"分析报告：{spec['question']}\n" + "\n".join(f"{k}. {t}" for k, t in enumerate(analyst_texts, 1))
        rules["reporter"].append({"when": ["【角色：reporter】", tag], "replies": [report]})
        task = {
            "id": tid,
            "dataset": "penguins",
            "question": spec["question"],
            "subquestions": subs,
            "expected": expected,
            "timeout_s": TIMEOUT_S,
        }
        files[HERE / "tasks" / tid / "task.json"] = json.dumps(task, ensure_ascii=False, indent=2) + "\n"
    for role, rs in rules.items():
        path = ROOT / "tools" / "scripts" / f"data_{role}.json"
        files[path] = json.dumps({"role": role, "rules": rs}, ensure_ascii=False, indent=2) + "\n"
    return files


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="生成场景二的任务和模拟服务剧本")
    ap.add_argument("--check", action="store_true", help="只检查是否最新，不写文件")
    args = ap.parse_args(argv)
    stale = []
    for path, text in build().items():
        old = path.read_text(encoding="utf-8") if path.exists() else None
        if old == text:
            continue
        if args.check:
            stale.append(str(path.relative_to(ROOT)))
        else:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")
            print(f"写入 {path.relative_to(ROOT)}")
    if stale:
        print("下面的文件不是最新的，运行 python3 scenarios/data/gen_scripts.py：\n  " + "\n  ".join(stale))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
