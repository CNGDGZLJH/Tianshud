"""B0 的模型客户端：直连 OpenAI 兼容接口，不经过天枢的网关（规划书 9.2 节）。

为了对照公平，请求的写法和天枢网关（internal/gateway）保持一致：
  - 后端从同一份配置（configs/dev.yaml 的 gateway.backends）读，模型、地址、密钥环境变量都一样；
  - 请求体同样是 model、messages、temperature=0、tools（每个工具声明成任意对象），再并进后端配置的 extra_body
    （vLLM 上用它关 Qwen3 的思考模式，#9）；回复开头完整的思考块同样去掉，不进历史；
  - 工具提示词（ToolPrompt）一字不差，放在 messages 最后；
  - 工具调用的解析一样：先认原生 tool_calls，没有时按 {"tool": 名字, "args": {...}} 的文本约定解析；
  - 每个后端的并发上限取配置里的 max_inflight（网关按后端限流，B0 用信号量做同样的限制）。
B0 没有的是天枢的机制：没有优先级出队、没有共享段和稳定前缀、没有缓存亲和、没有全局 token 上限。

只用标准库。负责人：安南。
"""

from __future__ import annotations

import json
import os
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
REQUEST_TIMEOUT_S = 600


def tool_prompt(tools: list[str]) -> str:
    """和 internal/gateway/reply.go 的 ToolPrompt 一字不差。"""
    if not tools:
        return ""
    return (
        "可用的工具："
        + "、".join(tools)
        + "。需要调用工具时用函数调用；不能用函数调用时，只回复一个 JSON 对象，不要写别的："
        + '{"tool": "工具名", "args": {参数}}；'
        + "不需要调用工具时，直接回复正文；"
        + "任务里写明了要用哪些工具时，按顺序逐个调用，一个都不要跳过；都调用过以后，不要再调用工具，直接回复正文。"
    )


# 内置工具参数的 JSON Schema，和网关读同一个文件（internal/gateway/tool_schemas.json）
TOOL_SCHEMAS = json.loads((ROOT / "internal" / "gateway" / "tool_schemas.json").read_text(encoding="utf-8"))


def _sorted_keys(v):
    """和 Go 的 json.Marshal 编 map[string]any 一样，各层对象的键按字母序排。"""
    if isinstance(v, dict):
        return {k: _sorted_keys(v[k]) for k in sorted(v)}
    if isinstance(v, list):
        return [_sorted_keys(x) for x in v]
    return v


def tool_defs(tools: list[str]) -> list[dict]:
    """和 internal/gateway/reply.go 的 toolDefs 一致：内置工具按 tool_schemas.json 声明参数，其余是任意对象。

    参数的 JSON Schema 在网关里是 map，编码时键按字母序排；这里照排。vLLM 把工具声明原样写进提示词，
    键的顺序不同 prompt 就差几个 token，temperature 0 下模型会稳定地走向不同的回答（12.16 查 data-002）。
    """
    return [
        {
            "type": "function",
            "function": {
                "name": t,
                "description": "天枢工具 " + t + "，参数见工具说明",
                "parameters": _sorted_keys(TOOL_SCHEMAS.get(t, {"type": "object"})),
            },
        }
        for t in tools
    ]


# 和 gateway.reservedBody 一样：extra_body 不能覆盖的标准字段
RESERVED_BODY = {"model", "messages", "temperature", "max_tokens", "tools", "stream"}


def drop_think(text: str | None) -> str:
    """和 gateway.dropThink 一致：去掉开头写完整了的 <think>…</think> 和它后面的空白；没写完时原样返回。"""
    t = text or ""
    s = t.strip()
    if s.startswith("<think>") and "</think>" in s:
        return s.split("</think>", 1)[1].strip()
    return t


def parse_tool_call(text: str) -> dict | None:
    """和 gateway.ParseToolCall 一致：去掉开头的 <think>…</think> 思考块后（可以包在 ```json 代码块里），
    以带非空 tool 字段的 JSON 对象开头。一条回复里连写几个调用只取第一个；tool 是 none、null 时视为不调工具。"""
    s = drop_think(text)
    if s.startswith("```"):
        rest = s[3:]
        rest = rest[4:] if rest.startswith("json") else rest
        if "```" in rest:
            s = rest.split("```", 1)[0].strip()
    if not s.startswith("{"):
        return None
    try:
        obj, _ = json.JSONDecoder().raw_decode(s)
    except ValueError:
        return None
    if not isinstance(obj, dict) or not isinstance(obj.get("tool"), str):
        return None
    if obj["tool"].strip().lower() in ("", "none", "null"):
        return None
    args = obj.get("args")
    return {"name": obj["tool"], "args": args if isinstance(args, dict) else {}}


@dataclass
class Backend:
    name: str
    base_url: str
    model: str
    api_key: str = ""
    max_inflight: int = 8
    extra_body: dict = field(default_factory=dict)

    @classmethod
    def from_config(cls, name: str = "", config: Path | None = None) -> Backend:
        """从 configs/dev.yaml（或给定的配置）读一个后端；name 为空时用 gateway.default。"""
        import yaml  # 只有读配置时才需要 PyYAML（开发依赖里有）

        cfg = yaml.safe_load((config or ROOT / "configs" / "dev.yaml").read_text(encoding="utf-8"))["gateway"]
        name = name or cfg["default"]
        for b in cfg["backends"]:
            if b["name"] == name:
                key = os.environ.get(b["api_key_env"], "") if b.get("api_key_env") else ""
                extra = b.get("extra_body") or {}
                if bad := sorted(RESERVED_BODY & set(extra)):
                    raise ValueError(f"后端 {name} 的 extra_body 不能写标准字段 {bad}")
                return cls(name, b["base_url"], b.get("model", ""), key, int(b.get("max_inflight") or 8), dict(extra))
        raise KeyError(f"配置里没有后端 {name}")


@dataclass
class Reply:
    text: str
    tool_call: dict | None
    history: str  # 存进对话历史的正文：原生工具调用没有正文，按文本约定记下来（同 ToolCall.History）


@dataclass
class Usage:
    """一次运行的用量，按 Agent 分开记。线程安全。"""

    per_agent: dict[str, dict[str, int]] = field(default_factory=dict)
    latencies_ms: list[float] = field(default_factory=list)
    lock: threading.Lock = field(default_factory=threading.Lock)

    def add(self, agent: str, u: dict, ms: float) -> None:
        cached = u.get("prompt_cache_hit_tokens") or (u.get("prompt_tokens_details") or {}).get("cached_tokens") or 0
        with self.lock:
            a = self.per_agent.setdefault(agent, {"prompt": 0, "cached": 0, "output": 0, "calls": 0})
            a["prompt"] += int(u.get("prompt_tokens") or 0)
            a["cached"] += int(cached)
            a["output"] += int(u.get("completion_tokens") or 0)
            a["calls"] += 1
            self.latencies_ms.append(ms)

    def total(self, key: str) -> int:
        with self.lock:
            return sum(a[key] for a in self.per_agent.values())

    def p95_ms(self) -> float | None:
        with self.lock:
            xs = sorted(self.latencies_ms)
        if not xs:
            return None
        return xs[min(len(xs) - 1, max(0, round(0.95 * len(xs)) - 1))]


class DeadlineError(RuntimeError):
    """整个任务的时间用完了。"""


class LLM:
    """直连一个后端。deadline 是 time.monotonic() 的时刻，过了就不再发请求。"""

    def __init__(self, backend: Backend, usage: Usage | None = None, deadline: float | None = None):
        self.backend = backend
        self.usage = usage or Usage()
        self.deadline = deadline
        self.sem = threading.BoundedSemaphore(max(1, backend.max_inflight))

    def chat(self, agent: str, messages: list[dict], tools: list[str]) -> Reply:
        msgs = [{"role": m["role"], "content": m["content"]} for m in messages]
        if p := tool_prompt(tools):
            msgs.append({"role": "system", "content": p})
        body = {"model": self.backend.model, "messages": msgs, "temperature": 0}
        if tools:
            body["tools"] = tool_defs(tools)
        for k, v in self.backend.extra_body.items():
            if k not in RESERVED_BODY:
                body[k] = v
        req = urllib.request.Request(
            self.backend.base_url.rstrip("/") + "/chat/completions",
            data=json.dumps(body, ensure_ascii=False).encode(),
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        if self.backend.api_key:
            req.add_header("Authorization", "Bearer " + self.backend.api_key)
        with self.sem:
            timeout = REQUEST_TIMEOUT_S
            if self.deadline is not None:
                timeout = self.deadline - time.monotonic()
                if timeout <= 0:
                    raise DeadlineError("任务时间已用完")
            t0 = time.monotonic()
            try:
                with urllib.request.urlopen(req, timeout=timeout) as resp:
                    data = json.loads(resp.read())
            except urllib.error.HTTPError as e:
                raise RuntimeError(f"模型后端 {self.backend.name} 返回 {e.code}：{e.read()[:300]!r}") from e
            except OSError as e:
                # 连不上、等回复时读超时（URLError、TimeoutError 都是 OSError）。12.16 补审时发现：原来这里不接，
                # 任务在等模型回复时到点，整个脚本崩掉、不出 CSV 行，bench/run.py 记成 status=error、出图时排除，
                # 等于把 B0 的超时从成功率的分母里拿掉了；天枢到点是杀掉 Agent 树、记一行 success=0。
                # 现在到点算 DeadlineError，其余算 RuntimeError，swe.py、data.py 照常跑隐藏测试、出一行。
                if self.deadline is not None and time.monotonic() >= self.deadline:
                    raise DeadlineError("任务时间已用完（等模型回复时到点）") from e
                raise RuntimeError(f"模型后端 {self.backend.name} 连接出错：{e}") from e
            ms = (time.monotonic() - t0) * 1000
        self.usage.add(agent, data.get("usage") or {}, ms)
        m = data["choices"][0]["message"]
        text = drop_think(m.get("content"))
        calls = m.get("tool_calls") or []
        if calls and (calls[0].get("function") or {}).get("name"):
            f = calls[0]["function"]
            try:
                args = json.loads(f.get("arguments") or "{}")
            except ValueError:
                args = {}
            tc = {"name": f["name"], "args": args if isinstance(args, dict) else {}}
            # 和 Go 的 json.Marshal 一样：键按字母序、没有空格（ToolCall.History）
            hist = text or json.dumps(
                {"args": tc["args"], "tool": tc["name"]}, ensure_ascii=False, separators=(",", ":"), sort_keys=True
            )
            return Reply(text, tc, hist)
        return Reply(text, parse_tool_call(text), text)
