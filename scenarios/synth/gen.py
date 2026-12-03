"""scenarios/synth/gen.py：场景三的合成负载生成器（规划书 9.1.3 节）。

造出可控的多 Agent 负载，专门做机制实验（E1 调度、E4 容错）和扩展性实验（E8）：
  - Agent 数 N（10 到 200）、DAG 的层数和扇出可调；
  - 每个 Agent 跑若干步，每一步是一次模型调用（打到模拟服务，新输入和输出的 token 数按对数正态分布抽，
    视图开头的系统前缀里有多少比例是所有 Agent 共用的可调）加一次工具动作（按比例抽 CPU 计算、
    申请内存、睡眠，用量按分布抽）；
  - 故障按给定概率注入（崩溃、内存超限、卡死）。
不追求真实，追求可控和可复现：负载完全由配置和种子决定，同一个种子两次生成的 JSON 逐字节相同，
文字内容（agent.py 现场生成）也只由种子、节点和步号决定。

用法：python3 scenarios/synth/gen.py --preset default --n 50 --seed 1 -o w.json
      python3 scenarios/synth/gen.py --preset smoke --stats        只看统计，不写文件
负责人：安南。
"""

from __future__ import annotations

import argparse
import dataclasses
import hashlib
import json
import math
import random
import sys
from dataclasses import dataclass, field
from pathlib import Path

VERSION = 1  # 负载格式的版本，改了字段就加一

# 和 tools/mock_llm.py 一致的模拟耗时，用来估计每个节点要跑多久（给调度器的 est）
PREFILL_MS_PER_TOK = 0.05
DECODE_MS_PER_TOK = 20.0
MIB = 1 << 20


@dataclass
class Config:
    """负载的全部参数。字段名就是 JSON 里的键，命令行用 --字段名（下划线换成连字符）覆盖。"""

    n_agents: int = 20
    layers: int = 4
    fanout: float = 2.0  # 每层的宽度是上一层的 fanout 倍；1 表示各层一样宽
    extra_dep_prob: float = 0.2  # 除了主父节点，再依赖上一层另一个节点的概率
    steps_min: int = 2
    steps_max: int = 5
    prompt_tokens: int = 600  # 每一步新输入的 token 数的中位数（对数正态）
    prompt_sigma: float = 0.5
    output_tokens: int = 120  # 每一步输出的 token 数的中位数（对数正态）
    output_sigma: float = 0.5
    prefix_tokens: int = 1500  # 视图开头的系统前缀长度
    shared_ratio: float = 0.8  # 系统前缀里所有 Agent 共用的比例，其余每个 Agent 各不相同
    tool_mix: dict = field(default_factory=lambda: {"cpu": 0.4, "mem": 0.3, "sleep": 0.3})
    cpu_ms: float = 200.0  # CPU 计算时长的均值（指数分布），按进程 CPU 时间计，争抢时墙钟会变长
    mem_mb_min: int = 16
    mem_mb_max: int = 128
    sleep_ms: float = 300.0  # 睡眠时长的均值（指数分布）
    fault_prob: float = 0.0  # 每个 Agent 注入故障的概率
    fault_mix: dict = field(default_factory=lambda: {"crash": 0.5, "oom": 0.3, "hang": 0.2})
    oom_mb: int = 2048  # 内存超限故障申请到多少 MB 为止；要大于 tianshud 给的内存配额才会触发 OOM
    hang_s: float = 600.0  # 卡死故障睡多久
    fault_repeat: int = 1  # 同一节点前几次运行注入故障：1 = 只在第一次（重启后能恢复），0 = 每次都注入


PRESETS = {
    # 单元测试和冒烟用：小、快，不注入会吃内存或卡住的故障
    "smoke": Config(
        n_agents=10,
        layers=3,
        fanout=2.0,
        steps_min=1,
        steps_max=2,
        prompt_tokens=64,
        output_tokens=16,
        prefix_tokens=256,
        cpu_ms=20,
        mem_mb_min=1,
        mem_mb_max=4,
        sleep_ms=20,
        fault_mix={"crash": 1.0},
    ),
    "default": Config(),
    # E1 调度：DAG 更深、CPU 和内存压力更大，突出关键路径和准入的差别
    "e1": Config(n_agents=50, layers=6, fanout=1.5, cpu_ms=500, mem_mb_min=64, mem_mb_max=512),
    # E4 容错：故障概率用 --fault-prob 取 0、0.05、0.1、0.2
    "e4": Config(n_agents=30, layers=4, fault_prob=0.1),
    # E8 扩展性：N 用 --n-agents 取 10、50、100、200，每个 Agent 轻量，压的是 tianshud 本身
    "e8": Config(n_agents=100, layers=5, fanout=2.0, steps_min=2, steps_max=3, cpu_ms=50, sleep_ms=100),
}


def layer_widths(n: int, layers: int, fanout: float) -> list[int]:
    """把 n 个节点分到若干层，第 k 层的宽度正比于 fanout**k，每层至少一个（最大余数法）。"""
    layers = max(1, min(layers, n))
    weights = [fanout**k for k in range(layers)]
    total = sum(weights)
    spare = n - layers  # 每层先放一个，剩下的按权重分
    raw = [w / total * spare for w in weights]
    widths = [1 + int(r) for r in raw]
    left = n - sum(widths)
    order = sorted(range(layers), key=lambda k: (-(raw[k] - int(raw[k])), k))
    for k in order[:left]:
        widths[k] += 1
    return widths


def lognormal(rng: random.Random, median: float, sigma: float, lo: int, hi: int) -> int:
    return int(min(hi, max(lo, round(median * math.exp(rng.gauss(0, sigma))))))


def pick(rng: random.Random, mix: dict) -> str:
    """按比例抽一个键；键按字母序遍历，结果只由种子决定。"""
    keys = sorted(k for k, v in mix.items() if v > 0)
    x = rng.random() * sum(mix[k] for k in keys)
    for k in keys:
        x -= mix[k]
        if x < 0:
            return k
    return keys[-1]


def make_step(rng: random.Random, c: Config) -> dict:
    step = {
        "prompt_tokens": lognormal(rng, c.prompt_tokens, c.prompt_sigma, 8, 16 * c.prompt_tokens),
        "output_tokens": lognormal(rng, c.output_tokens, c.output_sigma, 4, 16 * c.output_tokens),
    }
    kind = pick(rng, c.tool_mix)
    if kind == "cpu":
        step["tool"] = {"kind": "cpu", "ms": round(rng.expovariate(1 / c.cpu_ms), 1)}
    elif kind == "mem":
        step["tool"] = {"kind": "mem", "mb": rng.randint(c.mem_mb_min, c.mem_mb_max)}
    else:
        step["tool"] = {"kind": "sleep", "ms": round(rng.expovariate(1 / c.sleep_ms), 1)}
    return step


def estimate(node: dict, c: Config) -> tuple[float, dict]:
    """节点要跑多久（秒，按模拟服务的耗时算）和资源需求（调度器的 est、demand）。"""
    ms, mem_mb, cpu = 0.0, 0, 0.2
    ctx = c.prefix_tokens
    for s in node["steps"]:
        ctx += s["prompt_tokens"]
        ms += ctx * PREFILL_MS_PER_TOK + s["output_tokens"] * DECODE_MS_PER_TOK
        ctx += s["output_tokens"]
        t = s["tool"]
        if t["kind"] == "mem":
            mem_mb = max(mem_mb, t["mb"])
            ms += 100  # agent.py 申请完内存会持有 100 ms
        else:
            ms += t["ms"]
            cpu = 1.0 if t["kind"] == "cpu" else cpu
    demand = {"cpu": cpu, "mem": float((64 + mem_mb) * MIB)}  # 64 MB 是 Python 解释器本身
    return round(ms / 1000, 3), demand


def generate(c: Config, seed: int) -> dict:
    """生成一份负载。只依赖 c 和 seed。"""
    rng = random.Random(f"tianshu-synth/{seed}")
    widths = layer_widths(c.n_agents, c.layers, c.fanout)
    nodes, prev, idx = [], [], 0
    for k, w in enumerate(widths):
        cur = []
        for j in range(w):
            nid = f"n{idx:03d}"
            idx += 1
            deps = []
            if prev:
                deps.append(prev[j * len(prev) // w])
                if len(prev) > 1 and rng.random() < c.extra_dep_prob:
                    other = rng.choice([p for p in prev if p != deps[0]])
                    deps.append(other)
            n_steps = rng.randint(c.steps_min, c.steps_max)
            node = {"id": nid, "layer": k, "deps": sorted(deps), "steps": [make_step(rng, c) for _ in range(n_steps)]}
            node["fault"] = None
            if rng.random() < c.fault_prob:
                node["fault"] = {"kind": pick(rng, c.fault_mix), "step": rng.randrange(n_steps)}
            node["est"], node["demand"] = estimate(node, c)
            nodes.append(node)
            cur.append(nid)
        prev = cur
    return {"version": VERSION, "seed": seed, "config": dataclasses.asdict(c), "nodes": nodes}


def dumps(w: dict) -> str:
    return json.dumps(w, ensure_ascii=False, sort_keys=True, indent=1) + "\n"


def digest(w: dict) -> str:
    """负载的指纹，写进结果 CSV，以后能核对两次运行用的是不是同一份负载。"""
    return hashlib.sha256(dumps(w).encode()).hexdigest()[:12]


def stats(w: dict) -> dict:
    nodes = w["nodes"]
    finish: dict[str, float] = {}
    for n in nodes:  # 节点按层排好，依赖总在前面
        finish[n["id"]] = n["est"] + max((finish[d] for d in n["deps"]), default=0.0)
    children = {n["id"]: 0 for n in nodes}
    for n in nodes:
        for d in n["deps"]:
            children[d] += 1
    parents = [n for n in nodes if children[n["id"]]]
    tools: dict[str, int] = {}
    widths: dict[int, int] = {}
    layer_mem: dict[int, float] = {}
    for n in nodes:
        widths[n["layer"]] = widths.get(n["layer"], 0) + 1
        layer_mem[n["layer"]] = layer_mem.get(n["layer"], 0.0) + n["demand"]["mem"]
        for s in n["steps"]:
            tools[s["tool"]["kind"]] = tools.get(s["tool"]["kind"], 0) + 1
    return {
        "n_agents": len(nodes),
        "layers": len(widths),
        "widths": [widths[k] for k in sorted(widths)],
        "edges": sum(len(n["deps"]) for n in nodes),
        "avg_fanout": round(sum(children[n["id"]] for n in parents) / len(parents), 2) if parents else 0.0,
        "steps": sum(len(n["steps"]) for n in nodes),
        "tools": dict(sorted(tools.items())),
        "faults": sum(1 for n in nodes if n["fault"]),
        "serial_s": round(sum(n["est"] for n in nodes), 2),
        "critical_path_s": round(max(finish.values()), 2),
        "peak_layer_mem_mb": round(max(layer_mem.values()) / MIB),
        "digest": digest(w),
    }


def config_from_args(a: argparse.Namespace) -> Config:
    c = dataclasses.replace(PRESETS[a.preset])
    for f in dataclasses.fields(Config):
        v = getattr(a, f.name, None)
        if v is not None:
            setattr(c, f.name, json.loads(v) if f.type == "dict" else v)
    return c


def add_config_args(ap: argparse.ArgumentParser) -> None:
    ap.add_argument("--preset", default="default", choices=sorted(PRESETS))
    ap.add_argument("--seed", type=int, default=0)
    for f in dataclasses.fields(Config):
        kind = {"int": int, "float": float, "dict": str}[f.type]
        hint = "JSON 对象，例如 '{\"cpu\": 1}'" if f.type == "dict" else None
        ap.add_argument("--" + f.name.replace("_", "-"), type=kind, default=None, help=hint)


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="生成场景三的合成负载")
    add_config_args(ap)
    ap.add_argument("-o", "--out", help="写到这个文件（不给就打到标准输出）")
    ap.add_argument("--stats", action="store_true", help="只打印统计")
    a = ap.parse_args(argv)
    w = generate(config_from_args(a), a.seed)
    if a.stats:
        print(json.dumps(stats(w), ensure_ascii=False))
    elif a.out:
        Path(a.out).write_text(dumps(w), encoding="utf-8")
        print(json.dumps(stats(w), ensure_ascii=False), file=sys.stderr)
    else:
        sys.stdout.write(dumps(w))
    return 0


if __name__ == "__main__":
    sys.exit(main())
