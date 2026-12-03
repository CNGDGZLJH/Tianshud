"""场景一的 Tester：针对 issue 写测试、跑测试，结果交给 Reviewer（规划书 9.1.1 节）。

由 Planner 派生。测试命令经 tianshud 的 bash 工具在沙箱里跑；测试输出只传句柄。负责人：安南。
"""

from common import ROLE_TOOLS, send, task_tag, think, worker


def test(me, ctx, team, msg):
    verdict, logs = think(me, ctx, ROLE_TOOLS["tester"])
    send(me, team["reviewer"], f"{verdict}{task_tag(team['task'])}", refs=list(msg.refs) + logs[-1:])


if __name__ == "__main__":
    worker("tester", test)
