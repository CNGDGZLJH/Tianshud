"""第 6 章验收用的 Agent 程序：由 bench/accept/ch6.py 经 tianshud 启动，按 argv 的模式做一件事，把结果写成 JSON。

用法（tianshud 启动，不手工运行）：ch6_agent.py <模式> <结果目录> [参数...]
    share-root    派生 5 个 share-child，等它们都退出
    share-child   视图：同一份角色说明 → 自己的任务 → 同一份仓库说明（共享段），调 3 次模型，记每次的用量；
                  写 ready 文件后等 runner 放行（runner 在这期间数 blobs/、跑 tsctl ctx）
    swap          read_file 读 50 KB 日志：视图里只有存根；按存根里的段 ID 用 ctx_read 读第 120–125 行
    budget        预算 8000，跑 40 步（模型调用 + read_file 读约 1200 token 的文件），每步记视图 token 数
    private-root  建一个私有的 history 段，派生 private-child 去读它
    private-child 用别人的私有段 ID 去映射、读正文、ctx_read，三种都应当 403
"""

from __future__ import annotations

import json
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


def dump(out: Path, name: str, obj) -> None:
    tmp = out / f".{name}.tmp"
    tmp.write_text(json.dumps(obj, ensure_ascii=False, indent=1), encoding="utf-8")
    tmp.rename(out / f"{name}.json")


def status_of(fn) -> int:
    try:
        fn()
    except TianshuError as e:
        return e.status
    return 200


def share_root(me: tianshu.Agent, out: Path) -> None:
    kids = [
        me.spawn(role="tester", inherit_ctx=False, program=[sys.executable, str(HERE), "share-child", str(out), str(i)])
        for i in range(5)
    ]
    dump(out, "share-root", {"me": me.id, "kids": [k.id for k in kids]})
    for k in kids:
        while True:
            try:
                k.wait(timeout_s=30)
                break
            except TianshuError as e:
                if e.status != 408:
                    raise


def share_child(me: tianshu.Agent, out: Path, idx: str) -> None:
    ctx = me.context()
    ctx.append("system", ROLE)
    ctx.append("user", f"子问题 {idx}：统计第 {idx} 季度的订单数。", kind="task")
    ctx.append("user", "\n".join([REPO_DOC_LINE] * 60), kind="shared")  # 约 3 千字的仓库说明，5 个 Agent 一字不差
    usage = []
    for _ in range(3):
        r = me.llm(ctx)
        usage.append(r.usage)
    dump(out, f"share-{me.id}", {"me": me.id, "usage": usage, "view": ctx.view()})
    (out / f"ready-{me.id}").touch()
    deadline = time.monotonic() + 120
    while not (out / "release").exists() and time.monotonic() < deadline:
        time.sleep(0.2)


def wait_go(me: tianshu.Agent, out: Path) -> None:
    """-tool-input 只能分给 tianshud 启动时已有的 Agent：先报到，等 runner 带着输入重启 tianshud 后放行。"""
    (out / f"waiting-{me.id}").touch()
    deadline = time.monotonic() + 120
    while not (out / "go").exists():
        if time.monotonic() > deadline:
            raise TimeoutError("等 runner 放行超时")
        time.sleep(0.2)


def swap(me: tianshu.Agent, out: Path) -> None:
    wait_go(me, out)
    ctx = me.context()
    ctx.append("system", ROLE)
    res = me.tool("read_file", path="logs/test.log")
    ctx.append_tool_result(res)
    stub = me.client.request("GET", f"/v1/ctx/segments/{res['handle']}")["content"]
    view = ctx.view()
    ids = re.findall(r"[0-9a-f]{64}(?:@[\w.-]+)?", stub)
    full = next((i for i in ids if i != res["handle"]), ids[0] if ids else "")
    lines = ctx.read(full, 120, 125) if full else ""
    dump(out, "swap", {"handle": res["handle"], "stub": stub, "view": view, "full": full, "lines": lines})


def budget(me: tianshu.Agent, out: Path) -> None:
    wait_go(me, out)
    ctx = me.context()
    ctx.append("system", ROLE)
    ctx.append("user", "按顺序读 40 次 logs/step.txt，每次读完说一句进度。", kind="task")
    ctx.set_budget(8000)
    steps = []
    for i in range(40):
        r = me.llm(ctx)
        v = ctx.view()
        res = me.tool("read_file", path="logs/step.txt")
        ctx.append_tool_result(res)
        after = ctx.view()["tokens"]
        steps.append(
            {"step": i + 1, "view_tokens": v["tokens"], "after_tool": after, "budget": v["budget"], "usage": r.usage}
        )
    v = ctx.view()
    dump(out, "budget", {"steps": steps, "final": {"tokens": v["tokens"], "budget": v["budget"]}, "done": True})


def private_root(me: tianshu.Agent, out: Path) -> None:
    ctx = me.context()
    seg = ctx.append("user", "我的私有笔记：数据库口令放在保险柜第 3 格。")  # history 段，只属于我
    kid = me.spawn(
        role="tester", inherit_ctx=False, program=[sys.executable, str(HERE), "private-child", str(out), seg]
    )
    dump(out, "private-root", {"me": me.id, "seg": seg, "kid": kid.id})
    while True:
        try:
            kid.wait(timeout_s=30)
            break
        except TianshuError as e:
            if e.status != 408:
                raise


def private_child(me: tianshu.Agent, out: Path, seg: str) -> None:
    ctx = me.context()
    got = {
        "map": status_of(lambda: ctx.map([seg])),
        "get": status_of(lambda: me.client.request("GET", f"/v1/ctx/segments/{seg}")),
        "ctx_read": status_of(lambda: me.tool("ctx_read", id=seg, start=1, end=0)),
    }
    dump(out, "private-child", {"me": me.id, "seg": seg, "status": got, "view": ctx.view()})


def main() -> None:
    mode, out, rest = sys.argv[1], Path(sys.argv[2]), sys.argv[3:]
    me = tianshu.connect().self()
    try:
        {
            "share-root": lambda: share_root(me, out),
            "share-child": lambda: share_child(me, out, rest[0]),
            "swap": lambda: swap(me, out),
            "budget": lambda: budget(me, out),
            "private-root": lambda: private_root(me, out),
            "private-child": lambda: private_child(me, out, rest[0]),
        }[mode]()
    except Exception as e:  # 失败也留下记录，runner 据此判 FAIL
        dump(out, f"error-{mode}-{me.id}", {"error": repr(e)})
        raise
    finally:
        me.exit("ok")


if __name__ == "__main__":
    main()
