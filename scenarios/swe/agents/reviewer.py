"""场景一的 Reviewer：审补丁和测试结果，通过就告诉 Planner，不通过就经信箱打回给 Coder（规划书 9.1.1 节）。

打回超过 MAX_ROUNDS 次就告诉 Planner 放弃。负责人：安南。
"""

from common import GIVE_UP, MAX_ROUNDS, ROLE_TOOLS, send, task_tag, think, worker


class Reviewer:
    def __init__(self):
        self.rejects = 0

    def __call__(self, me, ctx, team, msg):
        tag = task_tag(team["task"])
        opinion, _ = think(me, ctx, ROLE_TOOLS["reviewer"])
        if opinion.startswith("通过"):
            me.send(team["planner"], f"通过{tag}：{opinion}", refs=msg.refs, kind="reply")
            return
        self.rejects += 1
        if self.rejects > MAX_ROUNDS:
            me.send(team["planner"], f"{GIVE_UP}{tag}：打回 {MAX_ROUNDS} 次仍未通过", kind="reply")
            return
        seg = ctx.append("user", f"【审查意见】{opinion}", kind="task")
        send(me, team["coder"], f"补丁打回，请按审查意见修改{tag}", refs=[seg])


if __name__ == "__main__":
    worker("reviewer", Reviewer())
