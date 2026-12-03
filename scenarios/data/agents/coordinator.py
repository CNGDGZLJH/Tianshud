"""场景二的 Coordinator：读分析问题和数据说明，拆成 3 到 5 个子问题，派生 Analyst 并行计算、Reporter 汇总
（规划书 9.1.2 节）。

由 tianshud 按任务启动。任务的 prompt 第一行是「【任务：<任务 ID>】」，第二行起是「分析问题：…」；
数据说明由 run.py 在任务的工作目录里放成 <数据集>.md（和 <数据集>.csv 放在一起）。负责人：安南。
"""

import re
import sys
import time
from pathlib import Path

from common import DONE, IDLE_S, exit_with, report_key, send, team_key, think
from roles import ROLE_PROMPTS, ROLE_TOOLS, parse_subquestions, sub_tag, task_tag

import tianshu

HERE = Path(__file__).resolve().parent
WAIT_S = 120  # 收到报告以后等每个子 Agent 退出的最长时间
POLL_S = 5  # 等报告时每隔这么久看一眼 Reporter 还在不在


def main() -> None:
    rt = tianshu.connect()
    me = rt.self()
    task = me.task()
    m = re.search(r"【任务：([^】]+)】", task.prompt)
    tid = m.group(1) if m else task.id
    desc_file = next(Path.cwd().glob("*.md"))

    # 1. 视图：系统说明 → 数据说明（共享段）→ 分析问题（task 段，之后原样交给 Reporter）
    ctx = me.context()
    ctx.append("system", ROLE_PROMPTS["coordinator"])
    desc_seg = ctx.append("user", desc_file.read_text(encoding="utf-8"), kind="shared")
    question_seg = ctx.append("user", task.prompt, kind="task")
    subs = parse_subquestions(think(me, ctx, ROLE_TOOLS["coordinator"]))
    if not subs:
        exit_with(me, f"失败：没有拆出子问题{task_tag(tid)}")

    # 2. 派生 Reporter 和 N 个 Analyst（不继承我的视图：它们的视图从自己的系统说明开始，和 B0 布局一致）
    def spawn(role: str):
        prog = [sys.executable, str(HERE / f"{role}.py")]
        return me.spawn(role=role, inherit_ctx=False, deps=[task.id], program=prog)

    reporter = spawn("reporter")
    analysts = [spawn("analyst") for _ in subs]
    team = {"coordinator": me.id, "reporter": reporter.id, "analysts": [a.id for a in analysts], "task": tid}
    me.board(team_key(me.id)).cas(0, team)

    # 3. 先告诉 Reporter 要等几份结论，再并行派活；消息里只有句柄，数据说明不复制（7.2 节）
    send(me, reporter.id, f"共 {len(subs)} 个子问题{task_tag(tid)}", [question_seg], kind="notify", count=False)
    for k, (a, sub) in enumerate(zip(analysts, subs, strict=False), 1):
        send(me, a.id, f"{task_tag(tid)}{sub_tag(k)}\n子问题：{sub}", [desc_seg])

    # 4. 等 Reporter 交报告，回收子 Agent（类似 wait 回收子进程）
    verdict = "超时"
    deadline = time.monotonic() + IDLE_S
    while time.monotonic() < deadline:
        msg = me.recv(timeout_s=POLL_S)
        if msg is None:
            if reporter.acb().get("state") in ("EXITED", "FAILED"):  # Reporter 没交报告就退出了，不再干等
                verdict = "失败：Reporter 已退出"
                break
            continue
        if msg.from_ == reporter.id and msg.text.startswith(DONE):
            verdict = DONE
            break
    for kid in [reporter, *analysts]:
        try:
            kid.wait(timeout_s=WAIT_S)
        except tianshu.TianshuError as e:
            print(f"等 {kid.id} 退出失败：{e}", file=sys.stderr)
    report, _ = me.board(report_key(me.id)).get()
    exit_with(me, f"{verdict}{task_tag(tid)}：报告 {len(report or '')} 字")


if __name__ == "__main__":
    main()
