"""bench/vllm_metrics.py：抓 vLLM 的 /metrics，汇总前缀缓存命中、KV 抢占等指标（规划书 6.8 节、6.9 节第 7 步）。

用法（vLLM 在 3090 上，开发机先做端口转发，见 docs/env.md「3090 上的 vLLM」）：

    python bench/vllm_metrics.py                      # 打印一次汇总
    python bench/vllm_metrics.py --json               # 汇总输出成 JSON，给实验脚本用
    python bench/vllm_metrics.py probe                # 同一个长前缀请求发两次，看前缀缓存命中涨了多少

指标名以 vLLM 0.8.5.post1（V1 引擎）实际的 /metrics 输出为准，见 bench/tests/data/vllm-0.8.5-metrics.txt。
换 vLLM 版本时先对照新版本的输出改 METRICS。
负责人：安南。
"""

import argparse
import json
import random
import sys
import time
import urllib.request

DEFAULT_URL = "http://127.0.0.1:8000"

# 汇总里的字段 -> vLLM 0.8.5.post1 的指标名。多个标签组合（多个 engine、finished_reason）的值相加。
METRICS = {
    # 前缀缓存（累计值）。0.8.5 的 V1 引擎按 KV 块计，不是按 token：queries 是查询的完整块数，
    # hits 是命中的块数；一块 block_size 个 token（见 vllm:cache_config_info，默认 16）。
    # 实测 7861 token 的 prompt 查询数 +491 = 7861 // 16。
    "prefix_cache_queries": "vllm:gpu_prefix_cache_queries_total",
    "prefix_cache_hits": "vllm:gpu_prefix_cache_hits_total",
    # KV cache 不够时被抢占的请求数（累计）
    "num_preemptions": "vllm:num_preemptions_total",
    # 当前状态
    "requests_running": "vllm:num_requests_running",
    "requests_waiting": "vllm:num_requests_waiting",
    "gpu_cache_usage": "vllm:gpu_cache_usage_perc",  # 0 到 1
    # token 计数（累计）
    "prompt_tokens": "vllm:prompt_tokens_total",
    "generation_tokens": "vllm:generation_tokens_total",
    "requests_finished": "vllm:request_success_total",
    # 直方图只取 _sum 和 _count，算平均值
    "ttft_sum_s": "vllm:time_to_first_token_seconds_sum",
    "ttft_count": "vllm:time_to_first_token_seconds_count",
    "prefill_sum_s": "vllm:request_prefill_time_seconds_sum",
    "prefill_count": "vllm:request_prefill_time_seconds_count",
}

# 累计量：probe 前后相减有意义的字段
COUNTERS = [
    "prefix_cache_queries",
    "prefix_cache_hits",
    "num_preemptions",
    "prompt_tokens",
    "generation_tokens",
    "requests_finished",
    "ttft_sum_s",
    "ttft_count",
    "prefill_sum_s",
    "prefill_count",
]


def parse(text):
    """解析 Prometheus 文本格式，返回 {指标名: [(标签字典, 值), ...]}。只认本脚本用得到的简单写法。"""
    out = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        if "{" in line:
            name, rest = line.split("{", 1)
            labels_s, value_s = rest.rsplit("}", 1)
            labels = _parse_labels(labels_s)
        else:
            name, value_s = line.split(None, 1)
            labels = {}
        value_s = value_s.split()[0]  # 去掉可能跟在后面的时间戳
        try:
            value = float(value_s)
        except ValueError as e:
            raise ValueError(f"解析指标 {name} 的值 {value_s!r}: {e}") from e
        out.setdefault(name, []).append((labels, value))
    return out


def _parse_labels(s):
    labels = {}
    i = 0
    while i < len(s):
        eq = s.index("=", i)
        key = s[i:eq].strip().lstrip(",").strip()
        if s[eq + 1] != '"':
            raise ValueError(f"标签 {key} 的值没有引号: {s!r}")
        j = eq + 2
        buf = []
        while s[j] != '"':
            if s[j] == "\\":
                j += 1
            buf.append(s[j])
            j += 1
        labels[key] = "".join(buf)
        i = j + 1
    return labels


def summarize(parsed):
    """把解析结果汇总成一个扁平字典；缺的指标记为 None。"""
    s = {}
    for field, name in METRICS.items():
        samples = parsed.get(name)
        s[field] = sum(v for _, v in samples) if samples else None
    info = parsed.get("vllm:cache_config_info")
    s["prefix_caching_enabled"] = info[0][0].get("enable_prefix_caching") == "True" if info else None
    s["block_size"] = int(info[0][0]["block_size"]) if info and "block_size" in info[0][0] else None
    _derive(s)
    if s["block_size"] and s["prefix_cache_hits"] is not None:
        s["prefix_hit_tokens"] = int(s["prefix_cache_hits"]) * s["block_size"]  # 命中块数换算的 token 数
    else:
        s["prefix_hit_tokens"] = None
    return s


def _derive(s):
    q, h = s.get("prefix_cache_queries"), s.get("prefix_cache_hits")
    s["prefix_hit_rate"] = h / q if q else None
    s["ttft_mean_s"] = s["ttft_sum_s"] / s["ttft_count"] if s.get("ttft_count") else None
    s["prefill_mean_s"] = s["prefill_sum_s"] / s["prefill_count"] if s.get("prefill_count") else None


def delta(before, after):
    """两次汇总之间累计量的增量，以及增量对应的命中率、平均首 token 延迟。"""
    d = {}
    for k in COUNTERS:
        a, b = after.get(k), before.get(k)
        d[k] = a - b if a is not None and b is not None else None
    _derive(d)
    return d


def fetch(url, timeout=10):
    try:
        with urllib.request.urlopen(url.rstrip("/") + "/metrics", timeout=timeout) as r:
            return r.read().decode()
    except OSError as e:
        raise RuntimeError(f"抓取 {url}/metrics: {e}") from e


def snapshot(url):
    return summarize(parse(fetch(url)))


def _post(url, path, body, timeout):
    req = urllib.request.Request(
        url.rstrip("/") + path,
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.loads(r.read())
    except OSError as e:
        raise RuntimeError(f"请求 {url}{path}: {e}") from e


def served_model(url, timeout=10):
    try:
        with urllib.request.urlopen(url.rstrip("/") + "/v1/models", timeout=timeout) as r:
            return json.loads(r.read())["data"][0]["id"]
    except (OSError, KeyError, IndexError) as e:
        raise RuntimeError(f"读取 {url}/v1/models: {e}") from e


def long_prompt(n_lines, nonce):
    """确定的长前缀。开头放一个随机数，保证第一次一定不命中（之前跑过的 probe 留下的缓存用不上）。"""
    lines = [f"会话编号 {nonce}。下面是一份很长的项目说明，请记住全部内容。"]
    for i in range(n_lines):
        lines.append(f"第 {i} 条：Agent {i % 4} 在第 {i} 步调用工具 run_tests，退出码 {i % 3}，输出 {i * 7} 行日志。")
    lines.append("问题：一共有几条说明？只回答数字。")
    return "\n".join(lines)


def probe(url, model=None, n_lines=200, timeout=120):
    """同一个长前缀请求发两次，返回每次请求前后的指标增量。第二次应当命中前缀缓存。"""
    model = model or served_model(url)
    prompt = long_prompt(n_lines, random.randrange(10**12))
    body = {"model": model, "prompt": prompt, "max_tokens": 1, "temperature": 0}
    rounds = []
    before = snapshot(url)
    for i in (1, 2):
        t0 = time.monotonic()
        resp = _post(url, "/v1/completions", body, timeout)
        elapsed = time.monotonic() - t0
        after = snapshot(url)
        d = delta(before, after)
        d["round"] = i
        d["latency_s"] = round(elapsed, 4)
        d["usage_prompt_tokens"] = resp.get("usage", {}).get("prompt_tokens")
        rounds.append(d)
        before = after
    return {"model": model, "rounds": rounds, "after": before}


def _fmt(v):
    if v is None:
        return "-"
    if isinstance(v, float) and not v.is_integer():
        return f"{v:.4g}"
    return str(int(v)) if isinstance(v, float) else str(v)


def print_summary(s, out=sys.stdout):
    rows = [
        ("前缀缓存已打开", s.get("prefix_caching_enabled")),
        ("前缀缓存查询块数（累计）", s.get("prefix_cache_queries")),
        ("前缀缓存命中块数（累计）", s.get("prefix_cache_hits")),
        ("命中折合 token（累计）", s.get("prefix_hit_tokens")),
        ("前缀缓存命中率", s.get("prefix_hit_rate")),
        ("KV 抢占次数（累计）", s.get("num_preemptions")),
        ("正在推理 / 排队的请求", f"{_fmt(s.get('requests_running'))} / {_fmt(s.get('requests_waiting'))}"),
        ("KV cache 占用", s.get("gpu_cache_usage")),
        ("prompt / 生成 token（累计）", f"{_fmt(s.get('prompt_tokens'))} / {_fmt(s.get('generation_tokens'))}"),
        ("平均首 token 延迟（秒）", s.get("ttft_mean_s")),
        ("平均预填充时间（秒）", s.get("prefill_mean_s")),
    ]
    for k, v in rows:
        print(f"{k}：{v if isinstance(v, str) else _fmt(v)}", file=out)


def main(argv=None):
    ap = argparse.ArgumentParser(description="抓 vLLM 的 /metrics，汇总前缀缓存命中、KV 抢占等指标")
    ap.add_argument(
        "cmd", nargs="?", default="snap", choices=["snap", "probe"], help="snap：汇总一次；probe：发两次同前缀请求"
    )
    ap.add_argument("--url", default=DEFAULT_URL, help=f"vLLM 地址，默认 {DEFAULT_URL}")
    ap.add_argument("--model", help="probe 用的模型名，默认取 /v1/models 的第一个")
    ap.add_argument("--lines", type=int, default=200, help="probe 的长前缀有多少行（约 40 token 一行）")
    ap.add_argument("--json", action="store_true", help="输出 JSON")
    args = ap.parse_args(argv)
    try:
        result = snapshot(args.url) if args.cmd == "snap" else probe(args.url, args.model, args.lines)
    except (RuntimeError, ValueError) as e:
        print(f"错误：{e}", file=sys.stderr)
        return 1
    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
    elif args.cmd == "snap":
        print_summary(result)
    else:
        print(f"模型 {result['model']}，同一个长前缀请求发两次：")
        for r in result["rounds"]:
            print(
                f"  第 {r['round']} 次：prompt {r['usage_prompt_tokens']} token，"
                f"前缀缓存查询 +{_fmt(r['prefix_cache_queries'])} 块、命中 +{_fmt(r['prefix_cache_hits'])} 块，"
                f"耗时 {r['latency_s']}s"
            )
        print("之后的累计值：")
        print_summary(result["after"])
    return 0


if __name__ == "__main__":
    sys.exit(main())
