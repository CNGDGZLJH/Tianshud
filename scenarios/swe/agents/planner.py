"""场景一的 Planner：读 issue、定位文件、写计划，派生 Coder、Tester、Reviewer 并派活（规划书 9.1.1 节）。

由 tianshud 按任务启动（环境变量里有 TIANSHU_SOCK、TIANSHU_AGENT_ID）。任务的 prompt
以「【任务：<任务 ID>】」开头，后面是 issue 原文。负责人：安南。
"""

import re
import sys
from pathlib import Path

import faults
from common import DONE, GIVE_UP, ROLE_PROMPTS, ROLE_TOOLS, exit_with, recv_until, send, task_tag, team_key, think

import tianshu

HERE = Path(__file__).resolve().parent
WAIT_S = 120  # 收工以后等每个子 Agent 退出的最长时间


def main() -> None:
    rt = tianshu.connect()
    me = rt.self()
    task = me.task()
    m = re.search(r"【任务：([^】]+)】", task.prompt)
    tid = m.group(1) if m else task.id
    faults.bind("planner", tid)

    # 1. 读 issue、定位、写计划
    ctx = me.context()
    ctx.append("system", ROLE_PROMPTS["planner"])
    issue_seg = ctx.append("user", task.prompt, kind="task")
    plan, _ = think(me, ctx, ROLE_TOOLS["planner"])
    plan_seg = ctx.append("user", f"【修复计划】{plan}", kind="task")  # 计划单独成段，派活时只传句柄

    # 2. 派生三个子 Agent（动态派生，依赖本任务；上下文按引用继承）
    team = {"planner": me.id, "task": tid}
    kids = {}
    for role in ("coder", "tester", "reviewer"):
        kids[role] = me.spawn(
            role=role, inherit_ctx=False, deps=[task.id], program=[sys.executable, str(HERE / f"{role}.py")]
        )
        team[role] = kids[role].id
    me.board(team_key(me.id)).cas(0, team)  # 队伍名单放黑板，大家按角色找人

    # 3. 派活，等 Reviewer 的结论
    send(me, team["coder"], f"请按计划修复这个 issue{task_tag(tid)}", refs=[issue_seg, plan_seg])
    verdict = "超时"
    while True:
        msg = recv_until(me)
        if msg is None:
            break
        # 通过只认 Reviewer；放弃谁都可以报（Reviewer 打回太多次，或者某个角色出错）
        passed = msg.from_ == team["reviewer"] and msg.text.startswith("通过")
        if passed or (msg.from_ in team.values() and msg.text.startswith(GIVE_UP)):
            verdict = msg.text[:2]
            break

    # 4. 收工：通知子 Agent 退出并回收（类似 wait 回收子进程）
    for kid in kids.values():
        me.send(kid.id, f"{DONE}{task_tag(tid)}", kind="notify")
    for kid in kids.values():
        kid.wait(timeout_s=WAIT_S)
    exit_with(me, f"{verdict}{task_tag(tid)}")


if __name__ == "__main__":
    main()
