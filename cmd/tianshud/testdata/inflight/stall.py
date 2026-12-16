"""挂死测试用的 Agent：第一代调一次接口后睡死（不冻结、不退出），第二代写结果退出。"""

import json
import os
import time

import tianshu

out = os.environ["M2_OUT"]
me = tianshu.connect().self()
info = me.acb()
marker = os.path.join(out, "stall-started")
if not os.path.exists(marker):
    open(marker, "w").close()
    time.sleep(300)
with open(os.path.join(out, "stall-done.json"), "w") as f:
    json.dump({"restarts": me.acb().get("restarts")}, f)
