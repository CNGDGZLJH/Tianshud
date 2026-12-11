"""M2 组合验收的探针：不继承视图的子 Agent，读父级段应被 403 拒绝。"""

import json
import os

from tianshu import TianshuError, connect

out = os.environ["M2_OUT"]
with open(os.path.join(out, "plan.json"), encoding="utf-8") as f:
    plan = json.load(f)

rt = connect()
me = rt.self()


def status(path: str) -> int:
    try:
        me.client.request("GET", path)
        return 200
    except TianshuError as err:
        return err.status


data = {
    "private_status": status("/v1/ctx/segments/" + plan["private"]),
    "shared_status": status("/v1/ctx/segments/" + plan["seg"]),
}
with open(os.path.join(out, "probe.json"), "w", encoding="utf-8") as f:
    json.dump(data, f)
