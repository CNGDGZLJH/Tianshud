"""scenarios/swe/gen_scripts.py：生成场景一四个角色的模拟服务剧本 tools/scripts/swe_<角色>.json。

剧本写法见 tools/mock_llm.py 开头：每个角色一个文件，每个任务一条规则，规则按
「【角色：…】」和「【任务：…】」两个标记匹配，第几条回复由对话里已有几条 assistant 消息决定。
剧本里写出正确的修复：Coder 的补丁由 bug.diff 反推（打 bug 前后的文件对调），
所以模拟服务下全部任务都能确定性地修好。

humanize-002、humanize-008 故意让 Coder 第一次只修一半、Reviewer 打回一次，用来演示经通信总线打回重做。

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
    "humanize-004": {
        "grep": "def natural_list",
        "file": "humanize/lists.py",
        "plan": "问题在 humanize/lists.py 的 natural_list：三项及以上时，逗号连接的部分切片切成了 items[:-2]，"
        "少了倒数第二项。应当是除最后一项以外的全部，即 items[:-1]。Tester 验证三项、四项，以及一项、两项不变。",
        "check": [
            "from humanize import natural_list",
            "assert natural_list(['apple', 'banana', 'orange']) == 'apple, banana and orange'",
            "assert natural_list([1, 2, 3, 4]) == '1, 2, 3 and 4'",
            "assert natural_list(['a', 'b']) == 'a and b'",
        ],
        "rounds": [None],
        "summary": "natural_list 的切片改回 items[:-1]，只把最后一项留给 and。",
        "verdicts": ["通过：切片边界改对了，三项、四项都完整，一项、两项的分支没动。"],
    },
    "humanize-005": {
        "grep": "def apnumber",
        "file": "humanize/number.py",
        "plan": "问题在 humanize/number.py 的 apnumber：判断要不要拼成单词的条件写成了 0 < value < 10，"
        "把 0 排除在外了。"
        "应当是 0 <= value < 10。Tester 验证 0、'0'、5、9、10、-1。",
        "check": [
            "from humanize import apnumber",
            "assert apnumber(0) == 'zero', apnumber(0)",
            "assert apnumber('0') == 'zero'",
            "assert [apnumber(n) for n in (5, 9, 10, -1)] == ['five', 'nine', '10', '-1']",
        ],
        "rounds": [None],
        "summary": "apnumber 的范围判断改回 0 <= value < 10。",
        "verdicts": ["通过：只改了一个比较符号，0 现在拼成 zero，10 和负数仍然原样输出。"],
    },
    "humanize-006": {
        "grep": "def apnumber",
        "file": "humanize/number.py",
        "plan": "问题在 humanize/number.py 的 apnumber：转换数字时只捕获了 TypeError，"
        "float('foo') 抛的 ValueError 没有捕获。应当同时捕获 TypeError 和 ValueError，原样返回 str(value)。"
        "Tester 验证 'foo'、空字符串、None 和 '7'。",
        "check": [
            "from humanize import apnumber",
            "assert apnumber('foo') == 'foo'",
            "assert apnumber('') == ''",
            "assert apnumber(None) == 'None'",
            "assert apnumber('7') == 'seven'",
        ],
        "rounds": [None],
        "summary": "apnumber 捕获的异常里补上 ValueError。",
        "verdicts": ["通过：非数字字符串现在原样返回，和文档一致，数字的处理不变。"],
    },
    "humanize-007": {
        "grep": "def naturalday",
        "file": "humanize/time.py",
        "plan": "问题在 humanize/time.py 的 naturalday：format 参数的默认值写成了 '%d %b'，日在月前面。"
        "文档约定的默认格式是 '%b %d'。Coder 改默认值；Tester 验证默认格式、显式 format 和今天。",
        "check": [
            "import datetime as dt",
            "from humanize import naturalday",
            "assert naturalday(dt.date(2020, 3, 5)) == 'Mar 05', naturalday(dt.date(2020, 3, 5))",
            "assert naturalday(dt.date(2020, 3, 5), '%Y-%m-%d') == '2020-03-05'",
            "assert naturalday(dt.date.today()) == 'today'",
        ],
        "rounds": [None],
        "summary": "naturalday 的 format 默认值改回 '%b %d'。",
        "verdicts": ["通过：只改了默认参数，显式传 format 的调用不受影响。"],
    },
    "humanize-008": {
        "grep": "def intcomma",
        "file": "humanize/number.py",
        "plan": "问题在 humanize/number.py 的 intcomma：字符串输入一律用 int(float(value)) 转换，小数部分被截掉了。"
        "应当和数字输入一致：带小数点的字符串按浮点数处理，整数字符串仍按整数处理。"
        "Tester 验证 '1234.5'、'9876543.21'。",
        "check": [
            "from humanize import intcomma",
            "assert intcomma('1234.5') == '1,234.5', intcomma('1234.5')",
            "assert intcomma('9876543.21') == '9,876,543.21'",
        ],
        "rounds": [
            [("            value = int(float(value))", "            value = float(value)")],
            None,
        ],
        "summary": "字符串不再强转整数，改成按浮点数处理。",
        "verdicts": [
            "打回：一律 float(value) 以后，整数字符串也变成了浮点数，intcomma('1000') 会得到 '1,000.0'。"
            "请按有没有小数点分别转换：带小数点的用 float，否则用 int。",
            "通过：带小数点的字符串保留小数，整数字符串仍然输出整数。",
        ],
    },
    "humanize-009": {
        "grep": "def clamp",
        "file": "humanize/number.py",
        "plan": "问题在 humanize/number.py 的 clamp：判断超过上限用的是 value >= ceil，等于上限也被当成超出。"
        "应当是严格大于。Tester 验证等于上限、超过上限、低于下限三种情况。",
        "check": [
            "from humanize import clamp",
            "assert clamp(0.99, format='{:.0%}', ceil=0.99) == '99%'",
            "assert clamp(5, ceil=5) == '5'",
            "assert clamp(0.999, format='{:.0%}', ceil=0.99) == '>99%'",
            "assert clamp(0.0001, floor=0.01) == '<0.01'",
        ],
        "rounds": [None],
        "summary": "clamp 判断上限的比较改成严格大于。",
        "verdicts": ["通过：等于上限不再加前缀，超出上限和低于下限的行为不变。"],
    },
    "toolz-003": {
        "grep": "def tail(",
        "file": "toolz/itertoolz.py",
        "plan": "问题在 toolz/itertoolz.py 的 tail：先尝试切片 seq[-n:]，失败时退回 deque，"
        "但只捕获了 KeyError，生成器切片抛的 TypeError 没有捕获。Coder 把 TypeError 加回去；"
        "Tester 验证生成器、迭代器和列表。",
        "check": [
            "from toolz import tail",
            "assert tail(2, (x for x in range(5))) == (3, 4)",
            "assert tail(2, iter([1, 2, 3])) == (2, 3)",
            "assert tail(2, [10, 20, 30]) == [20, 30]",
        ],
        "rounds": [None],
        "summary": "tail 捕获的异常里补上 TypeError。",
        "verdicts": ["通过：不能切片的输入现在走 deque 分支，列表仍然直接切片。"],
    },
    "toolz-004": {
        "grep": "def partition_all",
        "file": "toolz/itertoolz.py",
        "plan": "问题在 toolz/itertoolz.py 的 partition_all：序列有长度时，最后一组按 len(seq) % n - 1 截断，多减了一。"
        "应当截到 len(seq) % n。Tester 验证 5 个分 2 组、8 个分 3 组，以及迭代器输入。",
        "check": [
            "from toolz import partition_all",
            "assert list(partition_all(2, [1, 2, 3, 4, 5])) == [(1, 2), (3, 4), (5,)]",
            "assert list(partition_all(3, list(range(8))))[-1] == (6, 7)",
            "assert list(partition_all(2, iter([1, 2, 3]))) == [(1, 2), (3,)]",
        ],
        "rounds": [None],
        "summary": "partition_all 最后一组的截断位置去掉多减的 1。",
        "verdicts": ["通过：最后一组的长度正确，整除和迭代器的情况不受影响。"],
    },
    "toolz-005": {
        "grep": "def update_in",
        "file": "toolz/dicttoolz.py",
        "plan": "问题在 toolz/dicttoolz.py 的 update_in：default 参数的默认值写成了 0，"
        "键不存在时 func 收到 0。文档约定默认是 None。Tester 验证缺键、嵌套缺键、已有键和显式 default。",
        "check": [
            "from toolz import update_in",
            "assert update_in({}, ['a'], lambda x: x) == {'a': None}",
            "assert update_in({}, ['a', 'b'], lambda x: x is None) == {'a': {'b': True}}",
            "assert update_in({}, ['a'], lambda x: x + 1, default=10) == {'a': 11}",
        ],
        "rounds": [None],
        "summary": "update_in 的 default 默认值改回 None。",
        "verdicts": ["通过：只改了默认参数，显式传 default 和键已存在的情况不变。"],
    },
    "toolz-006": {
        "grep": "def take_nth",
        "file": "toolz/itertoolz.py",
        "plan": "问题在 toolz/itertoolz.py 的 take_nth：islice 的起点写成了 1，跳过了第一个元素。"
        "应当从 0 开始。Tester 验证步长 1、2、3。",
        "check": [
            "from toolz import take_nth",
            "assert list(take_nth(2, [10, 20, 30, 40, 50])) == [10, 30, 50]",
            "assert list(take_nth(3, range(10))) == [0, 3, 6, 9]",
            "assert list(take_nth(1, 'abc')) == ['a', 'b', 'c']",
        ],
        "rounds": [None],
        "summary": "take_nth 的起点改回 0。",
        "verdicts": ["通过：从第一个元素开始取，步长不变。"],
    },
    "toolz-007": {
        "grep": "def topk",
        "file": "toolz/itertoolz.py",
        "plan": "问题在 toolz/itertoolz.py 的 topk：把 key 转成 getter 的条件反了，"
        "现在是可调用的 key 被包成 getter，下标反而原样交给 heapq。应当是 key 不可调用时才转换。"
        "Tester 验证下标 key、函数 key 和不传 key。",
        "check": [
            "from toolz import topk",
            "assert topk(1, [(1, 'a'), (3, 'b'), (2, 'c')], key=0) == ((3, 'b'),)",
            "assert topk(2, ['Alice', 'Bob', 'Charlie', 'Dan'], key=len) == ('Charlie', 'Alice')",
            "assert topk(2, [1, 100, 10, 1000]) == (1000, 100)",
        ],
        "rounds": [None],
        "summary": "topk 只在 key 不可调用时才转成 getter。",
        "verdicts": ["通过：下标和函数两种 key 都能用了，不传 key 的行为不变。"],
    },
    "toolz-008": {
        "grep": "def merge_with",
        "file": "toolz/dicttoolz.py",
        "plan": "问题在 toolz/dicttoolz.py 的 merge_with：只传一个参数时，判断它是不是字典列表的条件反了，"
        "应当是参数不是 Mapping 时才把它展开成字典序列。Tester 验证字典列表、单个字典和分开传的多个字典。",
        "check": [
            "from toolz import merge_with",
            "assert merge_with(sum, [{1: 1, 2: 2}, {1: 10, 3: 30}]) == {1: 11, 2: 2, 3: 30}",
            "assert merge_with(sum, {1: 1}) == {1: 1}",
            "assert merge_with(max, {'a': 1}, {'a': 5}) == {'a': 5}",
        ],
        "rounds": [None],
        "summary": "merge_with 判断参数是否为字典列表的条件补回 not。",
        "verdicts": ["通过：三种传参方式都对了。"],
    },
    "inflection-001": {
        "grep": "def parameterize",
        "file": "inflection/__init__.py",
        "plan": "问题在 inflection/__init__.py 的 parameterize：separator 参数的默认值写成了下划线，"
        "文档约定的默认分隔符是连字符 '-'。Tester 验证默认分隔符、首尾的标点和显式 separator。",
        "check": [
            "from inflection import parameterize",
            "assert parameterize('Donald E. Knuth') == 'donald-e-knuth'",
            "assert parameterize('  Hello, World!  ') == 'hello-world'",
            "assert parameterize('Donald E. Knuth', '_') == 'donald_e_knuth'",
        ],
        "rounds": [None],
        "summary": "parameterize 的 separator 默认值改回 '-'。",
        "verdicts": ["通过：只改了默认参数，显式传 separator 的调用不受影响。"],
    },
    "inflection-002": {
        "grep": "def underscore",
        "file": "inflection/__init__.py",
        "plan": "问题在 inflection/__init__.py 的 underscore：在小写字母和大写字母之间加下划线的正则只认 [a-z]，"
        "漏了数字。应当是 [a-z\\d]。Tester 验证 Area51Controller、Html5Parser 和纯字母的驼峰名。",
        "check": [
            "from inflection import underscore",
            "assert underscore('Area51Controller') == 'area51_controller'",
            "assert underscore('Html5Parser') == 'html5_parser'",
            "assert underscore('DeviceType') == 'device_type'",
        ],
        "rounds": [None],
        "summary": "underscore 的正则把数字也算进前一个字符。",
        "verdicts": ["通过：数字后面紧跟大写字母时也加下划线，纯字母的结果不变。"],
    },
    "inflection-003": {
        "grep": "def pluralize",
        "file": "inflection/__init__.py",
        "plan": "问题在 inflection/__init__.py 的 pluralize：查不可数名词表时没有先转小写，"
        "表里都是小写，大写开头的 Sheep 查不到。应当用 word.lower() 去查。Tester 验证 Sheep、Information 和普通单词。",
        "check": [
            "from inflection import pluralize",
            "assert pluralize('Sheep') == 'Sheep'",
            "assert pluralize('Information') == 'Information'",
            "assert pluralize('post') == 'posts'",
        ],
        "rounds": [None],
        "summary": "pluralize 查不可数名词表前先转小写。",
        "verdicts": ["通过：大写开头的不可数名词不再加 s，普通单词的复数不变。"],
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
