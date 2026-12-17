"""scenarios/synth/agent.py：场景三里每个 Agent 跑的程序（规划书 9.1.3 节）。

由 tianshud 按任务启动：python3 agent.py <负载文件> <节点 ID>（环境变量里有 TIANSHU_SOCK、TIANSHU_AGENT_ID）。
照负载文件里这个节点的描述执行：
  1. 视图开头放系统前缀：共用部分建成 shared 段（所有 Agent 内容相同，上下文管理器只存一份、
     模拟服务的前缀缓存能命中），其余部分是这个 Agent 自己的；
  2. 每一步追加一段新输入、调一次模型（末尾的「【输出：N】」让模拟服务回 N 个 token），
     再做一次工具动作：CPU 计算、申请内存或睡眠；
  3. 轮到注入故障的那一步，按故障类型崩溃（退出码 3）、一直申请内存直到被 OOM 杀掉、或者卡住不动。
工具动作在 Agent 自己的进程里做（也就在它的 cgroup 里），调度器和内存准入能看到它的 CPU、内存占用；
它不经过 /tool 接口，因为要的是可控的资源消耗，不是沙箱。
文字内容只由种子、节点和步号决定，同一份负载两次运行发给模型的 prompt 完全相同。

负责人：安南。
"""

from __future__ import annotations

import json
import os
import random
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parents[1] / "sdk" / "python"))

import tianshu  # noqa: E402

MIB = 1 << 20
PAGE = 4096
HOLD_S = 0.1  # 申请到的内存持有多久再释放
CRASH_CODE = 3

# 填充文字用的词表：全是 ASCII，模拟服务按 4 个字符算 1 个 token
WORDS = (
    "agent task plan code test review patch build query table index cache merge state queue "
    "graph node edge batch token model reply tool shell file path line value error retry"
).split()


def text(key: str, tokens: int) -> str:
    """长度正好 4*tokens 个字符的确定性文字（模拟服务按它算出 tokens 个 token）。"""
    if tokens <= 0:
        return ""
    rng = random.Random(key)
    need = 4 * tokens
    parts, size = [], 0
    while size < need:
        w = rng.choice(WORDS)
        parts.append(w)
        size += len(w) + 1
    return " ".join(parts)[:need].ljust(need)


def prefix_texts(w: dict, node: dict) -> tuple[str, str]:
    """(共用前缀, 自己的前缀)。共用前缀和种子、节点都无关，同一份负载里所有 Agent 一样。"""
    c = w["config"]
    shared = round(c["prefix_tokens"] * c["shared_ratio"])
    own = c["prefix_tokens"] - shared
    return text("tianshu-synth/shared-prefix", shared), text(f"{w['seed']}/{node['id']}/prefix", own)


def step_prompt(w: dict, node: dict, i: int) -> str:
    s = node["steps"][i]
    return text(f"{w['seed']}/{node['id']}/step{i}", s["prompt_tokens"]) + f"【输出：{s['output_tokens']}】"


def burn_cpu(ms: float) -> None:
    """消耗 ms 毫秒的 CPU 时间（按本线程的 CPU 时间计，和别人争 CPU 时墙钟会更长）。"""
    end = time.thread_time() + ms / 1000
    x = 0
    while time.thread_time() < end:
        for i in range(1000):
            x += i * i
    if x < 0:  # 防止循环被优化掉
        print(x)


def touch(mb: int) -> bytearray:
    """申请 mb MB 并把每一页都写一遍，让它真的占用物理内存。"""
    buf = bytearray(mb * MIB)
    for off in range(0, len(buf), PAGE):
        buf[off] = 1
    return buf


def do_tool(t: dict) -> None:
    if t["kind"] == "cpu":
        burn_cpu(t["ms"])
    elif t["kind"] == "mem":
        buf = touch(t["mb"])
        time.sleep(HOLD_S)
        del buf
    elif t["kind"] == "sleep":
        time.sleep(t["ms"] / 1000)
    else:
        raise ValueError(f"不认识的工具动作 {t['kind']!r}")


def fault_due(node_id: str, cfg: dict, workdir: Path | None = None) -> bool:
    """这次运行该不该注入故障。

    次数记在工作目录的计数文件里（tianshud 重启 Agent 时沿用原来的工作目录）。
    fault_repeat 次以内注入，0 表示每次都注入；老负载文件没有这个字段，按 1 算。
    """
    limit = cfg.get("fault_repeat", 1)
    mark = (workdir or Path.cwd()) / f".synth-fault-{node_id}"
    fired = int(mark.read_text()) if mark.exists() else 0
    if limit and fired >= limit:
        return False
    # 原子写：B0 的节点是同一进程里的线程，别的节点 os._exit 崩溃时这里可能正写到一半；
    # 直接 write_text 会留下空文件，之后每次重试读它都报错，重试次数被白白用光（12-17 修）。
    tmp = mark.with_name(f"{mark.name}.{os.getpid()}.tmp")
    tmp.write_text(str(fired + 1))
    os.replace(tmp, mark)
    return True


def inject(fault: dict, cfg: dict) -> None:
    """注入故障。正常情况下不会返回。"""
    print(json.dumps({"fault": fault["kind"], "step": fault["step"]}), flush=True)
    if fault["kind"] == "crash":
        os._exit(CRASH_CODE)
    if fault["kind"] == "oom":
        hold = []
        for _ in range(0, cfg["oom_mb"], 64):  # 一块 64 MB 地申请，等内存上限把进程杀掉
            hold.append(touch(64))
        os._exit(CRASH_CODE)  # 申请到 oom_mb 还没被杀，说明配额比它大；按崩溃处理
    if fault["kind"] == "hang":
        time.sleep(cfg["hang_s"])
        os._exit(CRASH_CODE)
    raise ValueError(f"不认识的故障 {fault['kind']!r}")


def main(argv=None) -> int:
    entered = time.monotonic_ns()
    argv = argv if argv is not None else sys.argv[1:]
    timing_dir = os.environ.get("TIANSHU_E1_TIMING_DIR")
    if len(argv) != (3 if timing_dir else 2):
        print("用法：agent.py <负载文件> <节点 ID> [提交时钟纳秒]", file=sys.stderr)
        return 2
    if timing_dir:
        agent_id = os.environ["TIANSHU_AGENT_ID"]
        sampled = Path(timing_dir, f"{agent_id}.submit_to_start")
        try:
            with sampled.open("x", encoding="utf-8") as stream:
                stream.write(str(entered - int(argv[2])))
        except FileExistsError:
            if not sampled.is_file():
                raise
    w = json.loads(Path(argv[0]).read_text(encoding="utf-8"))
    node = next(n for n in w["nodes"] if n["id"] == argv[1])
    me = tianshu.connect().self()
    ctx = me.context()
    shared, own = prefix_texts(w, node)
    if shared:
        ctx.append("system", shared, kind="shared")
    if own:
        ctx.append("system", own)
    fault = node.get("fault")
    log = []
    for i, s in enumerate(node["steps"]):
        if fault and fault["step"] == i and fault_due(node["id"], w["config"]):
            inject(fault, w["config"])
        ctx.append("user", step_prompt(w, node, i))
        t0 = time.monotonic()
        me.llm(ctx)
        t1 = time.monotonic()
        do_tool(s["tool"])
        log.append(
            {"step": i, "llm_ms": round((t1 - t0) * 1000, 1), "tool_ms": round((time.monotonic() - t1) * 1000, 1)}
        )
    result = json.dumps({"node": node["id"], "steps": log}, ensure_ascii=False)
    if timing_dir:
        Path(timing_dir, f"{agent_id}.json").write_text(result, encoding="utf-8")
    me.exit(result=result)
    return 0


if __name__ == "__main__":
    sys.exit(main())
