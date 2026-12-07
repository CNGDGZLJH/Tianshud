"""场景二的 Reporter：收齐各 Analyst 的结论，汇总成报告（规划书 9.1.2 节）。

由 Coordinator 派生。先收到 Coordinator 的通知（分析问题段的句柄、子问题个数），再收 N 份结论段的句柄，
按子问题编号依次映射进视图：「系统说明 → 分析问题 → 子问题 1 … 子问题 N」，和 B0 一致。
报告放上黑板（report_key），再告诉 Coordinator。负责人：安南。
"""

import re

from common import DONE, exit_with, recv_until, report_key, send, think
from roles import ROLE_PROMPTS, ROLE_TOOLS, task_tag

import tianshu
from tianshu import Message


def main() -> None:
    rt = tianshu.connect()
    me = rt.self()
    ctx = me.context()
    ctx.append("system", ROLE_PROMPTS["reporter"])
    coordinator = me.acb().get("parent") or ""
    want, question, tid = 0, [], ""
    findings: dict[int, Message] = {}
    while not want or len(findings) < want:
        msg = recv_until(me)
        if msg is None:
            exit_with(me, f"reporter 等结论超时，收到 {len(findings)}/{want or '?'} 份")
        m = re.search(r"共 (\d+) 个子问题", msg.text)
        if m and msg.from_ == (coordinator or msg.from_):
            want, question, coordinator = int(m.group(1)), msg.refs, msg.from_
            tid = (re.search(r"【任务：([^】]+)】", msg.text) or [None, ""])[1]
            continue
        k = re.search(r"子问题 (\d+)", msg.text)
        if k:
            findings[int(k.group(1))] = msg
    ctx.map(question)
    for k in sorted(findings):
        ctx.map(findings[k].refs)
    report = think(me, ctx, ROLE_TOOLS["reporter"])
    me.board(report_key(coordinator)).cas(0, report)
    send(me, coordinator, f"{DONE}{task_tag(tid)}", kind="reply", count=False)
    exit_with(me, f"reporter 汇总了 {len(findings)} 份结论")


if __name__ == "__main__":
    main()
