"""场景二的 Analyst：收一个子问题，用 bash 跑 Python 算数据，把结论交给 Reporter（规划书 9.1.2 节）。

由 Coordinator 派生，只处理一个子问题，交完结论就退出。派活消息带着数据说明的句柄：先映射进视图，
再写子问题，视图布局是「系统说明 → 数据说明 → 子问题」，和 B0 一致。结论单独新建一个 task 段，
发给 Reporter 时只传句柄。负责人：安南。
"""

import re

from common import StepLimitError, exit_with, recv_until, send, team_key, think
from roles import MAX_STEPS, NO_RESULT, ROLE_PROMPTS, ROLE_TOOLS

import tianshu


def main() -> None:
    rt = tianshu.connect()
    me = rt.self()
    ctx = me.context()
    ctx.append("system", ROLE_PROMPTS["analyst"])
    msg = recv_until(me)
    if msg is None:
        exit_with(me, "analyst 等派活超时")
    if msg.refs:
        ctx.map(msg.refs)  # 数据说明：共享段，正文不复制
    ctx.append("user", msg.text)
    m = re.search(r"【子问题：(\d+)】.*?\n子问题：(.*)", msg.text, re.S)
    k, sub = int(m.group(1)), m.group(2)
    try:
        text = think(me, ctx, ROLE_TOOLS["analyst"])
    except StepLimitError:
        # 崩溃会被监督器重启，可派活消息已经收过，重启后只能空等；照样交一条结论，让 Reporter 收尾
        text = NO_RESULT.format(MAX_STEPS)

    coordinator = me.acb().get("parent") or msg.from_
    team, _ = me.board(team_key(coordinator)).get()
    finding = ctx.append("user", f"子问题 {k}：{sub}\n{text}", kind="task")
    send(me, team["reporter"], f"子问题 {k} 的结论", [finding], kind="reply")
    exit_with(me, f"analyst 子问题 {k} 完成")


if __name__ == "__main__":
    main()
