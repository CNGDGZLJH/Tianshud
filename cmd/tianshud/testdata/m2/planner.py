"""M2 组合验收的计划者：建段、派生 coder（视图按引用继承）、发一条带段句柄的消息。"""

import json
import os

from tianshu import connect

out = os.environ["M2_OUT"]
rt = connect()
me = rt.self()

seg = me.context().append("task", "M2 组合任务段：改 humanize 的边界", "task")
private = me.context().append("history", "私有思考：这段不该被没有句柄的 Agent 读到")

here = os.path.dirname(os.path.abspath(__file__))
coder = me.spawn("coder", program=["python3", os.path.join(here, "coder.py")])

# 先落盘再发消息：coder 收到消息后才读 plan.json，避免竞争。
with open(os.path.join(out, "plan.json"), "w", encoding="utf-8") as f:
    json.dump({"seg": seg, "private": private, "coder": coder.id}, f)

me.send(coder.id, "请处理", refs=[seg])
