"""在途消息测试用的 Agent：第一代收到消息后、处理完之前崩溃，第二代应重新收到同一条。"""

import json
import os
import sys

import tianshu

out = os.environ["M2_OUT"]
me = tianshu.connect().self()
m = me.recv(timeout_s=20)
if m is None:
    sys.exit(3)
marker = os.path.join(out, "inflight-crashed")
if not os.path.exists(marker):
    open(marker, "w").close()
    os._exit(1)  # 模拟处理到一半崩溃
with open(os.path.join(out, "inflight-got.json"), "w") as f:
    json.dump({"id": m.id, "text": m.text, "restarts": me.acb().get("restarts")}, f, ensure_ascii=False)
