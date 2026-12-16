"""场景一四个角色共用的部分：角色说明、模型与工具的循环、收发消息的小工具。

四个角色都照规划书代码 3.2 写：模型调用（me.llm）和工具调用（me.tool）都陷入 tianshud，
Agent 自己不直连模型、不直接执行命令。角色之间经通信总线协作（第 7 章）：
信箱派活和回报（send/recv），黑板放队伍名单（board get/cas），消息只带段句柄（refs）。

协作流程：
    Planner ──派活──▶ Coder ──补丁──▶ Tester ──测试结果──▶ Reviewer
       ▲                ▲                                     │
       └────通过/放弃────┼─────────────────────────────────────┤
                        └──────────────打回────────────────────┘
Planner 收到「通过」或「放弃」后给三个子 Agent 发「收工」，等它们退出，自己再退出。

负责人：安南。
"""

from __future__ import annotations

import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "sdk" / "python"))
sys.path.insert(0, str(Path(__file__).resolve().parents[2]))  # scenarios/，msgcount 在这里

from msgcount import measure  # noqa: E402

import faults  # noqa: E402  实验 E4 的故障注入，平时不起作用

import tianshu  # noqa: E402
from tianshu import DaemonNotImplementedError, TianshuError  # noqa: E402

ROLES = ("planner", "coder", "tester", "reviewer")

# 每个角色的说明放在视图最前面（系统段）。「【角色：…】」也是模拟服务剧本按角色挑回复用的标记。
ROLE_PROMPTS = {
    "planner": (
        "【角色：planner】你是修 bug 小组的 Planner。读 issue，用 list_dir、grep、read_file 定位出问题的文件和函数，"
        "最后用几句话写出修复计划（改哪个文件、怎么改、要测哪些情况），不要调用工具时就是计划写完了。"
    ),
    "coder": (
        "【角色：coder】你是修 bug 小组的 Coder。按计划修改代码："
        "先用 read_file 看代码，再用 bash 执行 git apply 打补丁。"
        "改完用一句话说明改了什么。收到打回意见时按意见再改。"
    ),
    "tester": (
        "【角色：tester】你是修 bug 小组的 Tester。针对 issue 写测试并用 bash 运行，确认补丁修好了问题、没有改坏别的。"
        "最后一句以「测试通过」或「测试失败」开头。"
    ),
    "reviewer": (
        "【角色：reviewer】你是修 bug 小组的 Reviewer。审查补丁和测试结果："
        "改动是否最小、是否真正解决 issue、有没有副作用。"
        "最后一句以「通过」或「打回」开头，打回时写明原因。"
    ),
}

# 允许每个角色用的工具（实际能不能用由 tianshud 按 policies/<角色>.yaml 判定）
ROLE_TOOLS = {
    "planner": ["list_dir", "grep", "read_file"],
    "coder": ["read_file", "bash", "ctx_read"],
    "tester": ["bash", "read_file", "ctx_read"],
    "reviewer": ["read_file", "ctx_read"],
}

MAX_STEPS = 20  # 一次思考里最多调用几次模型，防止剧本或模型出错时死循环
# 护栏（12.11，天枢版和 B0 一字不差，tests 里核对）：模型把上一次失败的工具调用原样再发一次时不执行，
# 改为提示它换写法。真模型下常见 f-string 里写了真换行、同一条报错重发十几次，一次失控就让 E2 的
# token 翻几倍、掩盖机制本身的差别（docs/notes/2026-12-11-E2-token差.md）。8B 模型在 temperature 0 下常常
# 不理提示、照样重发，所以连续拦下 MAX_REPEATS 次就按步数用完结束这次思考。
MAX_REPEATS = 2
REPEAT_HINT = (
    "你这次的工具调用和上一次完全相同，上一次已经失败，这次没有执行。请先看上面的报错，换一种写法再调用"
    "（例如命令里 Python 字符串中的换行要写成 \\n 转义，不要直接换行）。"
)
MAX_ROUNDS = 3  # Reviewer 最多打回几次，超过就放弃
IDLE_S = 900  # 子 Agent 这么久收不到消息就自己退出，不留孤儿进程
DONE = "收工"
GIVE_UP = "放弃"  # 任务做不下去了：Reviewer 打回太多次，或者某个角色调接口出错


def task_tag(task_id: str) -> str:
    """任务标记，写进消息正文；模拟服务的剧本靠它区分任务。"""
    return f"【任务：{task_id}】"


def bytes_key(agent_id: str) -> str:
    """黑板上放这个 Agent 发出的消息字节数的键，run.py 汇总成 msg_bytes（实验 E5，和场景二一样）。"""
    return f"swe-bytes-{agent_id}"


def tokens_key(agent_id: str) -> str:
    """黑板上放这个 Agent 发出的消息 token 数的键（实验 E5，口径同 bytes_key，计数见 scenarios/msgcount.py）。"""
    return f"swe-tokens-{agent_id}"


_sent_bytes = 0
_sent_tokens = 0


def send(me: tianshu.Agent, to: str, text: str, refs: list[str] | None = None, kind: str = "request"):
    """发一条交接消息，并累计「Agent 之间传递的字节数」：正文加句柄 ID 的字节数（段正文不复制，不算）。

    和 B0（scenarios/b0/swe.py 的 Team.deliver）的口径对齐，只计 B0 里也计的四种交接：
    Planner → Coder 派活、Coder → Tester 补丁、Tester → Reviewer 测试结果、Reviewer → Coder 打回。
    通过、放弃、收工这些控制消息照旧用 me.send，不计。
    """
    global _sent_bytes, _sent_tokens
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


def team_key(planner_id: str) -> str:
    """黑板上放队伍名单的键（键里不能有 /，路由按一段匹配）。"""
    return f"swe-team-{planner_id}"


def think(me: tianshu.Agent, ctx: tianshu.Context, tools: list[str]) -> tuple[str, list[str]]:
    """反复调用模型，模型要工具就执行工具，直到模型给出不调工具的回复。

    返回 (最后的回复, 这次思考里得到的工具结果句柄)。工具被拒绝或执行失败时，
    把原因写进上下文让模型看到，接着想；tianshud 没实现的接口直接抛出。
    """
    handles: list[str] = []
    failed_call, repeats = None, 0  # 上一次失败的 (工具名, 参数)；连续原样重发了几次
    for _ in range(MAX_STEPS):
        faults.before_llm()  # 实验 E4：轮到计划里的故障就注入（没有故障计划时什么都不做）
        reply = me.llm(ctx, tools=tools)
        if reply.tool_call is None:
            return reply.text, handles
        name, args = reply.tool_call.name, reply.tool_call.args
        if failed_call == (name, args):
            repeats += 1
            if repeats >= MAX_REPEATS:
                raise RuntimeError(f"{me.id} 连续 {repeats + 1} 次发出同一条失败的工具调用")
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
        handles.append(res["handle"])
        failed_call = (name, args) if res.get("exit_code") else None
    raise RuntimeError(f"{me.id} 连续调用模型 {MAX_STEPS} 次仍没有结束")


def recv_until(me: tianshu.Agent, idle_s: float = IDLE_S, poll_s: float = 30) -> tianshu.Message | None:
    """阻塞收下一条消息；idle_s 秒都没有消息返回 None。"""
    deadline = time.monotonic() + idle_s
    while time.monotonic() < deadline:
        m = me.recv(timeout_s=min(poll_s, max(1.0, deadline - time.monotonic())))
        if m is not None:
            return m
    return None


def read_team(me: tianshu.Agent, planner_id: str) -> dict:
    """读黑板上的队伍名单 {"planner": id, "coder": id, "tester": id, "reviewer": id, "task": 任务}。"""
    value, _ = me.board(team_key(planner_id)).get()
    if not value:
        raise RuntimeError(f"黑板上没有队伍名单 {team_key(planner_id)}")
    return value


def worker(role: str, handle) -> None:
    """Coder、Tester、Reviewer 的主循环：收消息，交给 handle 处理，直到收到「收工」。

    handle(me, ctx, team, msg) 处理一条派活消息；它自己负责把结果发给下一个人。
    """
    rt = tianshu.connect()
    me = rt.self()
    ctx = me.context()
    ctx.append("system", ROLE_PROMPTS[role])
    planner = me.acb().get("parent") or ""
    team: dict = {}
    handled = 0
    while True:
        msg = recv_until(me)
        if msg is None:
            exit_with(me, f"{role} 等消息超时，处理了 {handled} 条")
            return
        if msg.kind == "notify" and msg.text.startswith(DONE):
            exit_with(me, f"{role} 收工，处理了 {handled} 条")
            return
        if not team:
            team = read_team(me, planner or msg.from_)
            faults.bind(role, team["task"])
        ctx.append("user", msg.text)
        if msg.refs:
            ctx.map(msg.refs)  # 句柄传递：段映射进我的视图，正文不复制（7.2 节）
        try:
            handle(me, ctx, team, msg)
        except DaemonNotImplementedError:
            raise
        except TianshuError as e:
            # 一次接口或工具失败不让 Agent 崩溃：崩溃重启后原来那条活已经取走，大家会互等到超时
            # （M1 联调差距清单第 4 项）。告诉 Planner 放弃这个任务，自己接着等消息。
            tag = task_tag(team["task"])
            me.send(team["planner"], f"{GIVE_UP}{tag}：{role} 出错（{e.status}）：{e.message}", kind="reply")
        handled += 1
