"""场景一的 Coder：按计划改代码，补丁交给 Tester；被 Reviewer 打回时按意见再改（规划书 9.1.1 节）。

由 Planner 派生。补丁用 git diff 取出，结果在 tianshud 里存成段，只把句柄发给 Tester。负责人：安南。
"""

from common import ROLE_TOOLS, send, task_tag, think, worker


class Coder:
    def __init__(self):
        self.base_refs: list[str] = []  # Planner 派活时给的 issue、计划

    def __call__(self, me, ctx, team, msg):
        if not self.base_refs:
            self.base_refs = list(msg.refs)
        summary, _ = think(me, ctx, ROLE_TOOLS["coder"])
        diff = me.tool("bash", cmd="git diff")
        ctx.append_tool_result(diff)
        send(
            me,
            team["tester"],
            f"补丁已写好，请跑测试{task_tag(team['task'])}：{summary}",
            refs=self.base_refs + [diff["handle"]],
        )


if __name__ == "__main__":
    worker("coder", Coder())
