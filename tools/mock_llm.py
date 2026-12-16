"""tools/mock_llm.py：假的模型服务，接口和 OpenAI 的 /v1/chat/completions 一致（规划书代码 2.2）。

用途：开发和性能实验时代替真模型。回复内容由剧本决定，延迟按 token 数模拟，
并模拟前缀缓存：同一前缀第二次出现时，预填充只算未命中的部分。
返回的 usage 里带 prompt_cache_hit_tokens、prompt_cache_miss_tokens，字段名和 DeepSeek API 一致。

用法：python3 mock_llm.py --port 8900 --script scripts/coder.json（在 tools/ 下运行）
      加 --no-delay 不模拟延迟（单元测试用）。--script 可以给好几次。

剧本有两种写法：
  1. JSON 数组：每个元素是一次回复，所有请求共用一个计数器，按顺序轮着给（最早的写法）。
  2. JSON 对象 {"role": 角色, "rules": [{"when": [子串...], "replies": [回复...]}, ...]}：
     请求的 prompt 里含有 when 的全部子串时用这条规则；第几条回复由对话里已有几条
     assistant 消息决定（第 0 条起，超出时给最后一条）。这样同一个角色在几个任务里、
     几个任务并发跑，回复都是确定的。场景一每个角色一个这样的文件（tools/scripts/swe_*.json）。
  回复是字符串时原样给；是对象时（例如 {"tool": "read_file", "args": {...}}）转成 JSON 字符串给，
  网关把这种回复解析成工具调用。
  故障注入（规划书 5.4.2 节，tsctl chaos llm）：POST /chaos {"error_rate": 0.3} 以后，
  30% 的 /chat/completions 请求直接返回 503；error_rate 设 0 恢复。启动时也可以用 --error-rate，
  --seed 固定抽样的随机种子（第 5 章补测要可复现）。GET /stats 返回收到的模型请求数、注入的 503 数
  和当前错误率，实验驱动据此算网关重试了几次。
  没有规则命中、最后一条消息里有「【输出：N】」时，回复 N 个 token 的填充文字（场景三的合成负载
  用它控制输出长度，见 scenarios/synth/）。

负责人：安南。
"""

import argparse
import collections
import hashlib
import json
import random
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PREFILL_MS_PER_TOK = 0.05  # 预填充每 token 的模拟耗时
DECODE_MS_PER_TOK = 20.0  # 解码每 token 的模拟耗时
CHUNK = 128  # 前缀缓存的块大小（字符）
OUT_MARK = re.compile(r"【输出：(\d+)】")  # 合成负载指定输出 token 数


def ntok(text):
    """粗略的 token 数：中文按字，英文按 4 字符一个。"""
    return max(1, int(sum(1 if ord(c) > 127 else 0.25 for c in text)))


class PrefixCache:
    """按块计算前缀命中：把 prompt 切成定长的块，块哈希串成链，
    从头开始连续命中的块才算命中（和推理引擎的前缀缓存一致）。"""

    def __init__(self, capacity=0):
        # capacity：最多记多少块（LRU 淘汰，和 vLLM 的前缀缓存一样）；0 表示不限。
        # 不限时缓存亲和（6.6 节）在模拟服务上看不出差别，E2 的亲和一档要给一个容量。
        self.keys = collections.OrderedDict()
        self.capacity = capacity
        self.lock = threading.Lock()

    def hits(self, prompt):
        h, hit_chars = hashlib.sha256(), 0
        with self.lock:
            for i in range(0, len(prompt) - len(prompt) % CHUNK, CHUNK):
                h.update(prompt[i : i + CHUNK].encode())
                key = h.hexdigest()
                if key in self.keys and hit_chars == i:
                    hit_chars = i + CHUNK
                self.keys[key] = True
                self.keys.move_to_end(key)
            while self.capacity and len(self.keys) > self.capacity:
                self.keys.popitem(last=False)
        total = ntok(prompt)
        return min(ntok(prompt[:hit_chars]) if hit_chars else 0, total), total


def pick_rule(rules, prompt):
    """返回 prompt 命中的第一条规则，没有命中返回 None。"""
    for r in rules:
        if all(w in prompt for w in r.get("when", [])):
            return r
    return None


def load_scripts(paths):
    """读若干剧本文件，返回 (按顺序给的回复列表, 规则列表)。"""
    seq, rules = [], []
    for path in paths:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
        if isinstance(data, list):
            seq.extend(data)
        elif isinstance(data, dict) and isinstance(data.get("rules"), list):
            rules.extend(data["rules"])
        else:
            raise ValueError(f"{path}：剧本应当是 JSON 数组，或带 rules 的 JSON 对象")
    return seq, rules


class Handler(BaseHTTPRequestHandler):
    script = ["好的，任务完成。"]
    rules = []
    delay = True
    cache = PrefixCache()
    turn = 0
    turn_lock = threading.Lock()
    error_rate = 0.0  # 故障注入：按这个比例返回 503
    rng = random.Random()
    stats_lock = threading.Lock()
    requests = 0  # 收到的 /chat/completions 请求数（含注入 503 的）
    injected = 0  # 其中注入 503 的

    def reply_json(self, code, obj):
        data = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def chaos(self):
        try:
            rate = float(json.loads(self.rfile.read(int(self.headers["Content-Length"])))["error_rate"])
        except (KeyError, TypeError, ValueError) as e:
            self.reply_json(400, {"error": f'需要 {{"error_rate": 0 到 1}}：{e}'})
            return
        if not 0 <= rate <= 1:
            self.reply_json(400, {"error": "error_rate 要在 0 到 1 之间"})
            return
        Handler.error_rate = rate
        self.reply_json(200, {"error_rate": rate})

    def do_GET(self):  # noqa: N802（http.server 规定的方法名）
        if self.path.rstrip("/") != "/stats":
            # 状态行只能是 latin-1，中文放进正文；否则 send_error 编码失败、直接断连，
            # 用 GET /v1/models 探活的驱动（bench/accept/ch6.py、tools/attacks/xread.py）就一直等到超时
            self.send_error(404, "Not Found", "GET 只支持 /stats")
            return
        with Handler.stats_lock:
            st = {"requests": Handler.requests, "injected_503": Handler.injected, "error_rate": Handler.error_rate}
        self.reply_json(200, st)

    def do_POST(self):  # noqa: N802（http.server 规定的方法名）
        if self.path.rstrip("/") == "/chaos":
            self.chaos()
            return
        if not self.path.rstrip("/").endswith("/chat/completions"):
            self.send_error(404, "只支持 /v1/chat/completions")
            return
        try:
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            prompt = "".join(m.get("content") or "" for m in body["messages"])
        except (KeyError, TypeError, ValueError) as e:
            self.send_error(400, f"请求格式不对：{e}")
            return
        with Handler.stats_lock:
            Handler.requests += 1
            fail = bool(Handler.error_rate) and Handler.rng.random() < Handler.error_rate
            Handler.injected += fail
        if fail:
            self.reply_json(503, {"error": {"message": "模拟服务故障注入：服务暂不可用", "type": "chaos"}})
            return
        hit, total = Handler.cache.hits(prompt)
        rule = pick_rule(Handler.rules, prompt)
        with Handler.turn_lock:
            want = OUT_MARK.search(body["messages"][-1].get("content") or "") if body["messages"] else None
            if rule is None and want:
                reply = "tok " * max(1, int(want.group(1)))  # 每 4 个 ASCII 字符算 1 个 token（ntok）
            elif rule is None:
                reply = Handler.script[Handler.turn % len(Handler.script)]
            else:
                n = sum(1 for m in body["messages"] if m.get("role") == "assistant")
                reply = rule["replies"][min(n, len(rule["replies"]) - 1)]
            Handler.turn += 1
            turn = Handler.turn
        if not isinstance(reply, str):
            reply = json.dumps(reply, ensure_ascii=False)
        out = ntok(reply)
        if Handler.delay:
            time.sleep(((total - hit) * PREFILL_MS_PER_TOK + out * DECODE_MS_PER_TOK) / 1000)
        resp = {
            "id": f"mock-{turn}",
            "object": "chat.completion",
            "model": body.get("model", "mock"),
            "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": reply}}],
            "usage": {
                "prompt_tokens": total,
                "completion_tokens": out,
                "total_tokens": total + out,
                "prompt_cache_hit_tokens": hit,
                "prompt_cache_miss_tokens": total - hit,
            },
        }
        data = json.dumps(resp, ensure_ascii=False).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, fmt, *args):  # 不往终端刷访问日志
        pass


def make_server(
    host="127.0.0.1", port=8900, script=None, delay=True, rules=None, cache_blocks=0, error_rate=0.0, seed=None
):
    """建一个服务（不启动），测试里用 port=0 让系统挑端口。"""
    Handler.script = script or ["好的，任务完成。"]
    Handler.rules = rules or []
    Handler.delay = delay
    Handler.cache = PrefixCache(cache_blocks)
    Handler.turn = 0
    Handler.error_rate = error_rate
    Handler.rng = random.Random(seed)
    Handler.requests = Handler.injected = 0
    return ThreadingHTTPServer((host, port), Handler)


def main():
    ap = argparse.ArgumentParser(description="模拟模型服务")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8900)
    ap.add_argument("--script", action="append", default=[], help="剧本文件，可以给好几次（写法见文件开头）")
    ap.add_argument("--no-delay", action="store_true", help="不模拟延迟")
    ap.add_argument("--cache-blocks", type=int, default=0, help="前缀缓存最多记多少块（每块 128 字符，LRU），0 不限")
    ap.add_argument(
        "--error-rate", type=float, default=0.0, help="故障注入：按这个比例返回 503（也可以运行时 POST /chaos 改）"
    )
    ap.add_argument("--seed", type=int, default=None, help="故障注入抽样的随机种子，缺省不固定")
    a = ap.parse_args()
    script, rules = load_scripts(a.script)
    srv = make_server(
        a.host,
        a.port,
        script or None,
        delay=not a.no_delay,
        rules=rules,
        cache_blocks=a.cache_blocks,
        error_rate=a.error_rate,
        seed=a.seed,
    )
    print(f"mock_llm 监听 http://{a.host}:{srv.server_address[1]}/v1", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
