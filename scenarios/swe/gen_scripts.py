"""scenarios/swe/gen_scripts.py：生成场景一四个角色的模拟服务剧本 tools/scripts/swe_<角色>.json。

剧本写法见 tools/mock_llm.py 开头：每个角色一个文件，每个任务一条规则，规则按
「【角色：…】」和「【任务：…】」两个标记匹配，第几条回复由对话里已有几条 assistant 消息决定。
剧本里写出正确的修复：Coder 的补丁由 bug.diff 反推（打 bug 前后的文件对调），
所以模拟服务下 5 个任务都能确定性地修好。

humanize-002 故意让 Coder 第一次只修一半、Reviewer 打回一次，用来演示经通信总线打回重做。

用法：python3 scenarios/swe/gen_scripts.py           重新生成
      python3 scenarios/swe/gen_scripts.py --check   只检查已提交的剧本是否最新（测试里用）
新增任务时在 SPECS 里加一项。负责人：安南。
"""

from __future__ import annotations

import argparse
import difflib
import json
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from validate import git_env

HERE = Path(__file__).resolve().parent
OUT = HERE.parents[1] / "tools" / "scripts"

# 每个任务：Planner 搜什么、读哪个文件、计划怎么写；Tester 的检查脚本；
# rounds 是 Coder 每一轮的改法 [(改前的一行, 改后的一行)]，None 表示照 bug.diff 改回去。
SPECS = {
    "humanize-001": {
        "grep": "def naturalsize",
        "file": "humanize/filesize.py",
        "plan": "问题在 humanize/filesize.py 的 naturalsize：字节数正好等于进制（1000 或 1024）时，"
        "走进了按 Bytes 显示的分支，那里的比较应当是严格小于。Coder 改这个比较；"
        "Tester 验证 1000、1024（binary、gnu）、999、1001 和负数。",
        "check": [
            "from humanize import naturalsize",
            "assert naturalsize(1000) == '1.0 kB', naturalsize(1000)",
            "assert naturalsize(1024, binary=True) == '1.0 KiB'",
            "assert naturalsize(1024, gnu=True) == '1.0K'",
            "assert naturalsize(999) == '999 Bytes'",
            "assert naturalsize(-1000) == '-1.0 kB'",
        ],
        "rounds": [None],
        "summary": "把 naturalsize 里按 Bytes 显示的条件从小于等于改成严格小于。",
        "verdicts": ["通过：只改了一个比较符号，issue 里的两种情况都覆盖到了，相邻的值不受影响。"],
    },
    "humanize-002": {
        "grep": "def naturalsize",
        "file": "humanize/filesize.py",
        "plan": "问题在 humanize/filesize.py 的 naturalsize：传入字符串时用 int() 转换，"
        "带小数点或科学计数法的字符串转不了。应当和传入 float 时一致，按浮点数处理。"
        "Tester 验证 '1536.5'、'2e6'、'4096' 三种字符串。",
        "check": [
            "from humanize import naturalsize",
            "assert naturalsize('1536.5') == '1.5 kB'",
            "assert naturalsize('2e6') == '2.0 MB'",
            "assert naturalsize('4096', binary=True) == '4.0 KiB'",
        ],
        "rounds": [
            [("        bytes_ = int(value)", "        bytes_ = int(float(value))")],
            [("        bytes_ = int(float(value))", "        bytes_ = float(value)")],
        ],
        "summary": "把字符串先转成浮点数再处理。",
        "verdicts": [
            "打回：int(float(value)) 会把小数部分截掉，传字符串 '1536.5' 和传 float 1536.5 的结果不一致，"
            "请直接用 float(value)，和非字符串的分支保持一致。",
            "通过：现在字符串和数值走同样的浮点计算，测试覆盖了小数和科学计数法。",
        ],
    },
    "humanize-003": {
        "grep": "def ordinal",
        "file": "humanize/number.py",
        "plan": "问题在 humanize/number.py 的 ordinal：11、12、13 结尾的数都应当用 th，"
        "现在的特殊情况列表漏了 13。Coder 把 13 加回去；Tester 验证 13、113、213 和 1、2、3、11、12、21、22、23。",
        "check": [
            "from humanize import ordinal",
            "assert ordinal(13) == '13th', ordinal(13)",
            "assert ordinal(113) == '113th'",
            "assert [ordinal(n) for n in (1, 2, 3, 11, 12, 23)] == ['1st', '2nd', '3rd', '11th', '12th', '23rd']",
        ],
        "rounds": [None],
        "summary": "ordinal 的特殊情况补上 13。",
        "verdicts": ["通过：特殊情况列表恢复成 11、12、13，其余后缀不变。"],
    },
    "toolz-001": {
        "grep": "def get_in",
        "file": "toolz/dicttoolz.py",
        "plan": "问题在 toolz/dicttoolz.py 的 get_in：取值失败时只捕获了 KeyError 和 TypeError，"
        "列表下标越界的 IndexError 没有捕获，所以不返回默认值。Coder 把 IndexError 加进捕获的异常；"
        "Tester 验证下标越界返回默认值、no_default=True 时仍然抛出。",
        "check": [
            "from toolz import get_in",
            "assert get_in(['rows', 5], {'rows': [1, 2]}, default=0) == 0",
            "assert get_in([0, 3], [[1, 2]]) is None",
            "try:",
            "    get_in([0, 3], [[1, 2]], no_default=True)",
            "except IndexError:",
            "    pass",
            "else:",
            "    raise AssertionError('no_default=True 时应当抛出 IndexError')",
        ],
        "rounds": [None],
        "summary": "get_in 捕获的异常里补上 IndexError。",
        "verdicts": ["通过：补上了 IndexError，no_default=True 时仍然把异常抛出去。"],
    },
    "toolz-002": {
        "grep": "def get(",
        "file": "toolz/itertoolz.py",
        "plan": "问题在 toolz/itertoolz.py 的 get：default 参数的默认值是 None，"
        "于是没传 default 时也走了返回默认值的分支。默认值应当是哨兵 no_default，表示没有默认值、要抛异常。"
        "Tester 验证越界下标抛 IndexError、缺失的键抛 KeyError、显式 default 仍然生效。",
        "check": [
            "from toolz import get",
            "for ind, seq, exc in [(10, [1, 2], IndexError), ('z', {'a': 1}, KeyError)]:",
            "    try:",
            "        get(ind, seq)",
            "    except exc:",
            "        pass",
            "    else:",
            "        raise AssertionError(f'get({ind!r}, ...) 应当抛出 {exc.__name__}')",
            "assert get(10, [1, 2], default=-1) == -1",
        ],
        "rounds": [None],
        "summary": "get 的 default 默认值改回哨兵 no_default。",
        "verdicts": ["通过：默认值改回哨兵，显式传 default 的行为不变。"],
    },
}


def buggy_file(task_dir: Path, path: str) -> str:
    """打上 bug.diff 以后 path 的内容。"""
    task = json.loads((task_dir / "task.json").read_text(encoding="utf-8"))
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp) / "repo"
        shutil.copytree(HERE / "repos" / task["repo"], work)
        subprocess.run(["git", "apply", "-p1", str(task_dir / "bug.diff")], cwd=work, env=git_env(), check=True)
        return (work / path).read_text(encoding="utf-8")


def unified(path: str, before: str, after: str) -> str:
    lines = difflib.unified_diff(
        before.splitlines(keepends=True), after.splitlines(keepends=True), f"a/{path}", f"b/{path}", n=3
    )
    return "".join(lines)


def coder_patches(tid: str, spec: dict) -> list[str]:
    """Coder 每一轮打的补丁（unified diff）。"""
    path = spec["file"]
    cur = buggy_file(HERE / "tasks" / tid, path)
    clean = (HERE / "repos" / json.loads((HERE / "tasks" / tid / "task.json").read_text())["repo"] / path).read_text(
        encoding="utf-8"
    )
    patches = []
    for edits in spec["rounds"]:
        if edits is None:
            nxt = clean
        else:
            nxt = cur
            for old, new in edits:
                if nxt.count(old) != 1:
                    raise ValueError(f"{tid}：{old!r} 在文件里出现了 {nxt.count(old)} 次")
                nxt = nxt.replace(old, new)
        patches.append(unified(path, cur, nxt))
        cur = nxt
    if cur != clean:
        raise ValueError(f"{tid}：Coder 最后一轮改完和干净的库不一致")
    return patches


def bash(cmd: str) -> dict:
    return {"tool": "bash", "args": {"cmd": cmd}}


def rule(role: str, tid: str, replies: list) -> dict:
    return {"when": [f"【角色：{role}】", f"【任务：{tid}】"], "replies": replies}


def build() -> dict[str, dict]:
    scripts = {r: {"role": r, "rules": []} for r in ("planner", "coder", "tester", "reviewer")}
    for tid, spec in SPECS.items():
        scripts["planner"]["rules"].append(
            rule(
                "planner",
                tid,
                [
                    {"tool": "grep", "args": {"pattern": spec["grep"], "path": "."}},
                    {"tool": "read_file", "args": {"path": spec["file"]}},
                    spec["plan"],
                ],
            )
        )
        coder, tester, reviewer = [], [], []
        check = "python3 - <<'EOF'\n" + "\n".join(spec["check"]) + "\nprint('ok')\nEOF"
        for i, patch in enumerate(coder_patches(tid, spec)):
            if i == 0:
                coder.append({"tool": "read_file", "args": {"path": spec["file"]}})
            coder.append(bash(f"git apply <<'EOF'\n{patch}EOF"))
            coder.append(spec["summary"] if i == 0 else "已按审查意见修改。")
            tester.append(bash(check))
            tester.append("测试通过：issue 里描述的情况都符合预期。")
        reviewer = spec["verdicts"]
        if len(reviewer) != len(spec["rounds"]):
            raise ValueError(f"{tid}：审查意见的条数应当等于 Coder 的轮数")
        scripts["coder"]["rules"].append(rule("coder", tid, coder))
        scripts["tester"]["rules"].append(rule("tester", tid, tester))
        scripts["reviewer"]["rules"].append(rule("reviewer", tid, reviewer))
    return scripts


def render(script: dict) -> str:
    return json.dumps(script, ensure_ascii=False, indent=2) + "\n"


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="生成场景一的模拟服务剧本")
    ap.add_argument("--check", action="store_true", help="只检查剧本是否最新")
    a = ap.parse_args(argv)
    stale = []
    for role, script in build().items():
        f = OUT / f"swe_{role}.json"
        text = render(script)
        if a.check:
            if not f.exists() or f.read_text(encoding="utf-8") != text:
                stale.append(f.name)
        else:
            f.write_text(text, encoding="utf-8")
            print(f"写好 {f.relative_to(HERE.parents[1])}")
    if stale:
        print(f"剧本不是最新的，运行 python3 scenarios/swe/gen_scripts.py：{stale}")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
