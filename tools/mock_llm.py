"""tools/mock_llm.py：假的模型服务，接口和 OpenAI 的 /v1/chat/completions 一致（规划书代码 2.2）。

用途：开发和性能实验时代替真模型。回复内容由剧本决定，延迟按 token 数模拟，
并模拟前缀缓存：同一前缀第二次出现时，预填充只算未命中的部分。
返回的 usage 里带 prompt_cache_hit_tokens、prompt_cache_miss_tokens，字段名和 DeepSeek API 一致。

用法：python3 tools/mock_llm.py --port 8900 --script tools/mock_scripts/coder.json
      加 --no-delay 不模拟延迟（单元测试用）。

负责人：安南。
"""

import argparse
import hashlib
import json
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PREFILL_MS_PER_TOK = 0.05  # 预填充每 token 的模拟耗时
DECODE_MS_PER_TOK = 20.0  # 解码每 token 的模拟耗时
CHUNK = 128  # 前缀缓存的块大小（字符）


def ntok(text):
    """粗略的 token 数：中文按字，英文按 4 字符一个。"""
    return max(1, int(sum(1 if ord(c) > 127 else 0.25 for c in text)))


class PrefixCache:
    """按块计算前缀命中：把 prompt 切成定长的块，块哈希串成链，
    从头开始连续命中的块才算命中（和推理引擎的前缀缓存一致）。"""

    def __init__(self):
        self.keys = set()
        self.lock = threading.Lock()

    def hits(self, prompt):
        h, hit_chars = hashlib.sha256(), 0
        with self.lock:
            for i in range(0, len(prompt) - len(prompt) % CHUNK, CHUNK):
                h.update(prompt[i : i + CHUNK].encode())
                key = h.hexdigest()
                if key in self.keys and hit_chars == i:
                    hit_chars = i + CHUNK
                self.keys.add(key)
        total = ntok(prompt)
        return min(ntok(prompt[:hit_chars]) if hit_chars else 0, total), total


class Handler(BaseHTTPRequestHandler):
    script = ["好的，任务完成。"]
    delay = True
    cache = PrefixCache()
    turn = 0
    turn_lock = threading.Lock()

    def do_POST(self):  # noqa: N802（http.server 规定的方法名）
        if not self.path.rstrip("/").endswith("/chat/completions"):
            self.send_error(404, "只支持 /v1/chat/completions")
            return
        try:
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            prompt = "".join(m.get("content") or "" for m in body["messages"])
        except (KeyError, TypeError, ValueError) as e:
            self.send_error(400, f"请求格式不对：{e}")
            return
        hit, total = Handler.cache.hits(prompt)
        with Handler.turn_lock:
            reply = Handler.script[Handler.turn % len(Handler.script)]
            Handler.turn += 1
            turn = Handler.turn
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


def make_server(host="127.0.0.1", port=8900, script=None, delay=True):
    """建一个服务（不启动），测试里用 port=0 让系统挑端口。"""
    Handler.script = script or ["好的，任务完成。"]
    Handler.delay = delay
    Handler.cache = PrefixCache()
    Handler.turn = 0
    return ThreadingHTTPServer((host, port), Handler)


def main():
    ap = argparse.ArgumentParser(description="模拟模型服务")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8900)
    ap.add_argument("--script", help="JSON 数组，每个元素是一次回复")
    ap.add_argument("--no-delay", action="store_true", help="不模拟延迟")
    a = ap.parse_args()
    script = None
    if a.script:
        with open(a.script, encoding="utf-8") as f:
            script = json.load(f)
    srv = make_server(a.host, a.port, script, delay=not a.no_delay)
    print(f"mock_llm 监听 http://{a.host}:{srv.server_address[1]}/v1", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
