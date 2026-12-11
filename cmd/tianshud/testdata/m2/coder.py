"""M2 组合验收的执行者：收消息、映射句柄、读共享段，并检查没有句柄的子 Agent 读不到。"""

import json
import os

from tianshu import connect

out = os.environ["M2_OUT"]
rt = connect()
me = rt.self()

msg = me.recv(timeout_s=20)
data = {"text": msg.text if msg else None, "refs": list(msg.refs) if msg else []}
if msg and msg.refs:
    me.context().map(msg.refs)
    data["shared_content"] = me.client.request("GET", "/v1/ctx/segments/" + msg.refs[0])["content"]

here = os.path.dirname(os.path.abspath(__file__))
probe = me.spawn("coder", inherit_ctx=False, program=["python3", os.path.join(here, "probe.py")])
probe.wait(timeout_s=30)

with open(os.path.join(out, "coder.json"), "w", encoding="utf-8") as f:
    json.dump(data, f)
