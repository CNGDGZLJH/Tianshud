"""演示视频「上下文共享与换出」一段用的 Agent 程序（由 tianshud 启动，不手工运行），做法同 bench/accept/ch6_agent.py，
只是做完以后停住，等 runner 放行（<结果目录>/release），录像时好用 tsctl ctx 看它的视图。

    ctx_demo_agent.py share-root  <结果目录>   派生 3 个 share-child，等它们退出
    ctx_demo_agent.py share-child <结果目录>   视图：角色说明 → 自己的子问题 → 同一份仓库说明（共享段），调 2 次模型
    ctx_demo_agent.py swap        <结果目录>   read_file 读 50 KB 日志（视图里只有存根），再用 ctx_read 换入几行
"""

from __future__ import annotations

import re
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path.insert(0, str(HERE.parents[2] / "sdk" / "python"))

import tianshu  # noqa: E402
from tianshu import TianshuError  # noqa: E402

ROLE = "你是数据分析助手。回答要简短。"
REPO_DOC_LINE = "本仓库是天枢的演示仓库：src/ 放源码，tests/ 放测试，docs/ 放文档，所有改动要先过 make check。"


def hold(out: Path, me: tianshu.Agent) -> None:
    (out / f"ready-{me.id}").touch()
    deadline = time.monotonic() + 300
    while not (out / "release").exists() and time.monotonic() < deadline:
        time.sleep(0.2)


def share_root(me: tianshu.Agent, out: Path) -> None:
    kids = [
        me.spawn(role="tester", inherit_ctx=False, program=[sys.executable, str(HERE), "share-child", str(out)])
        for _ in range(3)
    ]
    (out / "share-kids").write_text(" ".join(k.id for k in kids))
    for k in kids:
        while True:
            try:
                k.wait(timeout_s=30)
                break
            except TianshuError as e:
                if e.status != 408:
                    raise


def share_child(me: tianshu.Agent, out: Path) -> None:
    ctx = me.context()
    ctx.append("system", ROLE)
    ctx.append("user", f"子问题（{me.id}）：统计一个季度的订单数。", kind="task")
    ctx.append("user", "\n".join([REPO_DOC_LINE] * 60), kind="shared")  # 约 3 千字，三个 Agent 一字不差
    for _ in range(2):
        me.llm(ctx)
    hold(out, me)


def swap(me: tianshu.Agent, out: Path) -> None:
    ctx = me.context()
    ctx.append("system", ROLE)
    res = me.tool("read_file", path="logs/test.log")
    ctx.append_tool_result(res)
    stub = me.client.request("GET", f"/v1/ctx/segments/{res['handle']}")["content"]
    ids = re.findall(r"[0-9a-f]{64}(?:@[\w.-]+)?", stub)
    full = next((i for i in ids if i != res["handle"]), ids[0] if ids else "")
    lines = ctx.read(full, 120, 125) if full else ""
    size = (out / "logs" / "test.log").stat().st_size
    text = [
        f"read_file logs/test.log：原文 {size:,} 字节；放进视图的是存根，全文：",
        stub.rstrip(),
        "",
        "ctx_read 按段 ID 换入第 120–125 行：",
        str(lines).rstrip(),
    ]
    (out / "swap.txt").write_text("\n".join(text) + "\n", encoding="utf-8")
    hold(out, me)


def main() -> None:
    mode, out = sys.argv[1], Path(sys.argv[2])
    me = tianshu.connect().self()
    {"share-root": share_root, "share-child": share_child, "swap": swap}[mode](me, out)


if __name__ == "__main__":
    main()
