"""场景二（并行数据分析）三个天枢版角色共用的部分：模型与工具的循环、收消息、黑板上的队伍名单。

照规划书代码 3.2 写：模型调用（me.llm）和工具调用（me.tool）都陷入 tianshud。角色说明、工具表、
任务和子问题标记从 scenarios/data/roles.py 取，和 B0（scenarios/b0/data.py）一字不差（9.2 节）。

协作流程：
    Coordinator ──子问题＋数据说明的句柄──▶ Analyst × N（并行）──结论段的句柄──▶ Reporter
         │                                                                     │
         └──────────────────────分析问题段的句柄、子问题个数───────────────────▶│
    Reporter 把报告放上黑板、告诉 Coordinator；Coordinator 等子 Agent 都退出后自己退出。

数据说明是一个共享段（kind=shared），只存一份，N 个 Analyst 和 Coordinator 映射同一个句柄（6.2、7.2 节）；
各 Agent 的视图布局和 B0 相同，见 scenarios/data/README.md「消息布局」。负责人：安南。
"""

from __future__ import annotations

import sys
import time
from pathlib import Path

DATA = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(DATA.parents[1] / "sdk" / "python"))
sys.path.insert(0, str(DATA))
sys.path.insert(0, str(DATA.parent))  # scenarios/，msgcount 在这里

from msgcount import measure  # noqa: E402
from roles import MAX_REPEATS, MAX_STEPS, REPEAT_HINT  # noqa: E402

import tianshu  # noqa: E402
from tianshu import DaemonNotImplementedError, TianshuError  # noqa: E402

IDLE_S = 900  # 这么久收不到消息就自己退出，不留孤儿进程
DONE = "完成"


def team_key(coordinator_id: str) -> str:
    """黑板上放队伍名单的键（键里不能有 /）。"""
    return f"data-team-{coordinator_id}"


def bytes_key(agent_id: str) -> str:
    """黑板上放这个 Agent 发出的消息字节数的键，run.py 汇总成 msg_bytes（实验 E5）。"""
    return f"data-bytes-{agent_id}"


def tokens_key(agent_id: str) -> str:
    """黑板上放这个 Agent 发出的消息 token 数的键（实验 E5，口径同 bytes_key，计数见 scenarios/msgcount.py）。"""
    return f"data-tokens-{agent_id}"


_sent_bytes = 0
_sent_tokens = 0


def send(
    me: tianshu.Agent, to: str, text: str, refs: list[str] | None = None, kind: str = "request", count: bool = True
):
    """发消息，并累计「Agent 之间传递的字节数」：正文加句柄 ID 的字节数（段正文不复制，不算）。

    和 B0 的 msg_bytes 口径对齐，只计 B0 里也计的两类消息：Coordinator → Analyst 的派活、Analyst → Reporter
    的结论；Coordinator 和 Reporter 之间的协调消息（B0 的图里是隐式的边）传 count=False。
    """
    global _sent_bytes, _sent_tokens
    if count:
        b, t = measure(text, refs)
        _sent_bytes += b
        _sent_tokens += t
    return me.send(to, text, refs=refs, kind=kind)


def exit_with(me: tianshu.Agent, result: str) -> None:
    """把累计的字节数放上黑板，再退出。"""
    try:
        me.board(bytes_key(me.id)).cas(0, _sent_bytes)
        me.board(tokens_key(me.id)).cas(0, _sent_tokens)
    except TianshuError as e:
        print(f"记字节数失败：{e}", file=sys.stderr)
    me.exit(result=result)


def report_key(coordinator_id: str) -> str:
    """黑板上放最终报告的键，run.py 从这里取报告判分。"""
    return f"data-report-{coordinator_id}"


class StepLimitError(RuntimeError):
    """think() 的步数用完。"""


def think(me: tianshu.Agent, ctx: tianshu.Context, tools: list[str]) -> str:
    """反复调用模型，模型要工具就执行工具，直到模型给出不调工具的回复（和场景一的 think 相同）。"""
    failed_call, repeats = None, 0  # 上一次失败的 (工具名, 参数)；原样再发不执行（roles.REPEAT_HINT）
    for _ in range(MAX_STEPS):
        reply = me.llm(ctx, tools=tools)
        if reply.tool_call is None:
            return reply.text
        name, args = reply.tool_call.name, reply.tool_call.args
        if failed_call == (name, args):
            repeats += 1
            if repeats >= MAX_REPEATS:
                raise StepLimitError(f"{me.id} 连续 {repeats + 1} 次发出同一条失败的工具调用")
            ctx.append("user", REPEAT_HINT)
            continue
        repeats = 0
        try:
            res = me.tool(name, **args)
        except DaemonNotImplementedError:
            raise
        except TianshuError as e:
            ctx.append("user", f"工具 {name} 没有成功（{e.status}）：{e.message}")
            failed_call = (name, args)
            continue
        ctx.append_tool_result(res)
        failed_call = (name, args) if res.get("exit_code") else None
    raise StepLimitError(f"{me.id} 连续调用模型 {MAX_STEPS} 次仍没有结束")


def recv_until(me: tianshu.Agent, idle_s: float = IDLE_S, poll_s: float = 30) -> tianshu.Message | None:
    """阻塞收下一条消息；idle_s 秒都没有消息返回 None。"""
    deadline = time.monotonic() + idle_s
    while time.monotonic() < deadline:
        m = me.recv(timeout_s=min(poll_s, max(1.0, deadline - time.monotonic())))
        if m is not None:
            return m
    return None
