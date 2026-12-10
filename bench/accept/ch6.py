"""第 6 章（上下文管理器）验收标准的实机验证：起模拟服务和真 tianshud，逐条跑 ch6_agent.py，判 PASS/FAIL。

规划书第 6 章验收标准（docs/todo-annan.md 里同样的 5 条）：
    1 五个 Agent 共用同一份仓库说明时 blobs/ 里只有一份；tsctl ctx 能列出视图里的段和引用计数
    2 模拟服务下开稳定前缀布局，prompt_cache_hit_tokens 占比明显高于框架默认顺序（naive）
    3 50 KB 的日志在视图里只有存根，ctx_read 能读到要的那几行
    4 预算 8K 跑 40 步，视图始终不超预算，任务仍能完成
    5 Agent 拿不到别人私有段的内容（403）

每一条都重新起模拟服务和 tianshud（数据目录从空的开始）。tianshud 要 root，在 openEuler 虚拟机里跑：
    sudo .venv/bin/python bench/accept/ch6.py [--only 1,3] [--out /tmp/ch6]
需要先 make build。结果写进 --out 下的 summary.json，每条的原始记录在各自的子目录里。
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "sdk" / "python"))
import tianshu  # noqa: E402

AGENT = REPO / "bench" / "accept" / "ch6_agent.py"
SOCK = "/run/tianshu/tianshud.sock"
MOCK_PORT = 8900
# --backend vllm 时用真模型（3090 上的 vLLM）：第 2 条的命中率改从 vLLM 的 /metrics 取（0.8.5 的 V1 引擎
# 不在 usage 里填 cached_tokens），每档开始前清一次前缀缓存（vLLM 要以 VLLM_SERVER_DEV_MODE=1 启动）
BACKEND: dict = {"name": "mock", "url": "", "mock_args": []}

REPO_DOC_LINE = "本仓库是天枢的演示仓库：src/ 放源码，tests/ 放测试，docs/ 放文档，所有改动要先过 make check。"


def wait_for(check, timeout: float, what: str) -> None:
    end = time.time() + timeout
    while time.time() < end:
        if check():
            return
        time.sleep(0.2)
    raise RuntimeError(f"等 {what} 超时")


def mock_up() -> bool:
    try:
        urllib.request.urlopen(f"http://127.0.0.1:{MOCK_PORT}/v1/models", timeout=1)
        return True
    except OSError as e:
        return getattr(e, "code", None) is not None


def mock_port_busy() -> bool:
    """端口上已经有人在服务。多半是上次没收干净的模拟服务，它会让新起的那个绑不上，
    而 mock_up() 又会被旧服务骗过，验收跑出一份用错剧本的结果（12.10 的 tool-loop 就是这样 FAIL 的）。"""
    with socket.socket() as s:
        s.settimeout(0.5)
        return s.connect_ex(("127.0.0.1", MOCK_PORT)) == 0


def stop(p: subprocess.Popen | None) -> None:
    if p and p.poll() is None:
        p.send_signal(signal.SIGTERM)
        try:
            p.wait(5)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()


class Daemon:
    """一次验收用的模拟服务加 tianshud。"""

    def __init__(self, work: Path, ctx: dict, tool_inputs: list[str] | None = None):
        self.work, self.ctx, self.tool_inputs = work, ctx, tool_inputs or []
        self.mock = self.daemon = None

    def __enter__(self) -> Daemon:
        w = self.work
        w.mkdir(parents=True, exist_ok=True)
        py = sys.executable
        if mock_port_busy():
            raise RuntimeError(
                f"端口 {MOCK_PORT} 已经被别的模拟服务占用（多半是上次没收干净），先杀掉再跑："
                f"fuser -k {MOCK_PORT}/tcp；否则新起的模拟服务绑不上，验收会拿旧剧本跑出一份假结果"
            )
        self.mock = subprocess.Popen(
            [py, "tools/mock_llm.py", "--no-delay", "--port", str(MOCK_PORT), "--cache-blocks", "100000"]
            + BACKEND["mock_args"],
            cwd=REPO,
            stdout=open(w / "mock.log", "w"),
            stderr=subprocess.STDOUT,
        )
        wait_for(mock_up, 15, "模拟服务")
        if self.mock.poll() is not None:
            log = (w / "mock.log").read_text(encoding="utf-8", errors="replace")[-800:]
            raise RuntimeError(f"模拟服务起来后又退出了（端口被占？）：\n{log}")
        cfg = yaml.safe_load((REPO / "configs" / "dev.yaml").read_text(encoding="utf-8"))
        cfg["data_dir"] = str(w / "data")
        cfg["socket"] = SOCK
        cfg.setdefault("context", {}).update(self.ctx)
        cfg["gateway"]["default"] = BACKEND["name"]
        if BACKEND["name"] == "vllm":
            for b in cfg["gateway"]["backends"]:
                if b["name"] == "vllm":
                    b["base_url"] = BACKEND["url"] + "/v1"
        (w / "tianshud.yaml").write_text(yaml.safe_dump(cfg, allow_unicode=True), encoding="utf-8")
        Path(SOCK).parent.mkdir(parents=True, exist_ok=True)
        Path(SOCK).unlink(missing_ok=True)
        argv = ["bin/tianshud", "-config", str(w / "tianshud.yaml")]
        for ti in self.tool_inputs:
            argv += ["-tool-input", ti]
        self.daemon = subprocess.Popen(argv, cwd=REPO, stdout=open(w / "tianshud.log", "w"), stderr=subprocess.STDOUT)
        wait_for(lambda: Path(SOCK).exists(), 15, "tianshud")
        self.client = tianshu.Client(SOCK, agent_id="")
        return self

    def __exit__(self, *exc) -> None:
        stop(self.daemon)
        stop(self.mock)

    def submit(self, name: str, mode: str, out: Path) -> str:
        t = self.client.request(
            "POST",
            "/v1/tasks",
            {
                "id": f"ch6-{name}",
                "role": "tester",
                "prompt": f"第 6 章验收：{name}",
                "est": 10,
                "program": [sys.executable, str(AGENT), mode, str(out)],
                "workdir": str(out),
            },
        )
        return t["id"]

    def wait_task(self, tid: str, timeout: float = 180) -> dict:
        end = time.monotonic() + timeout
        while True:
            t = self.client.request("GET", f"/v1/tasks/{tid}")
            if t.get("state") in ("DONE", "FAILED") or time.monotonic() > end:
                return t
            time.sleep(0.3)

    def wait_agent(self, out: Path, result: str, agent: str, timeout: float = 300) -> str:
        """等 Agent 写出结果，再读它的 ACB 状态（终态以 ACB 为准）。"""
        wait_for(lambda: (out / f"{result}.json").exists() or bool(errors(out)), timeout, f"{agent} 的结果")
        end = time.monotonic() + 15
        while True:
            st = self.client.request("GET", f"/v1/agents/{agent}").get("state", "")
            if st in ("EXITED", "FAILED") or time.monotonic() > end:
                return st
            time.sleep(0.3)

    def tsctl(self, *args: str) -> str:
        r = subprocess.run(["bin/tsctl", "-sock", SOCK, *args], cwd=REPO, capture_output=True, text=True)
        return r.stdout + r.stderr


def load(out: Path, name: str) -> dict:
    p = out / f"{name}.json"
    return json.loads(p.read_text(encoding="utf-8")) if p.exists() else {}


def errors(out: Path) -> list[dict]:
    return [json.loads(p.read_text(encoding="utf-8")) for p in sorted(out.glob("error-*.json"))]


def hit_ratio(usages: list[dict]) -> tuple[int, int]:
    hit = total = 0
    for u in usages:
        hit += int(u.get("prompt_cache_hit_tokens", u.get("cached_tokens", 0)) or 0)
        total += int(u.get("prompt_tokens", 0) or 0)
    return hit, total


def vllm_prefix() -> tuple[float, float]:
    """vLLM /metrics 里前缀缓存的 (命中, 查询) 累计值，单位是 KV 块。"""
    text = urllib.request.urlopen(BACKEND["url"] + "/metrics", timeout=10).read().decode()
    got = {}
    for ln in text.splitlines():
        for k in ("hits", "queries"):
            if ln.startswith(f"vllm:gpu_prefix_cache_{k}_total"):
                got[k] = float(ln.rsplit(" ", 1)[1])
    return got.get("hits", 0.0), got.get("queries", 0.0)


def run_share(base: Path, layout: str, inspect: bool) -> dict:
    out = base / f"share-{layout}"
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    res: dict = {"layout": layout}
    if BACKEND["name"] == "vllm":
        req = urllib.request.Request(BACKEND["url"] + "/reset_prefix_cache", method="POST")
        urllib.request.urlopen(req, timeout=30)
        before = vllm_prefix()
    with Daemon(base / f"daemon-share-{layout}", {"layout": layout, "swap_out": True, "compress": "off"}) as d:
        tid = d.submit(f"share-{layout}", "share-root", out)
        wait_for(lambda: len(list(out.glob("ready-*"))) == 5 or bool(errors(out)), 120, "5 个子 Agent 就绪")
        if inspect:
            doc = "\n".join([REPO_DOC_LINE] * 60)
            digest = hashlib.sha256(doc.encode()).hexdigest()
            blobs = [p for p in (d.work / "data").rglob("*") if p.is_file() and "blobs" in p.parts]
            res["blobs_total"] = len(blobs)
            res["blobs_repo_doc"] = sum(1 for p in blobs if digest in p.name)
            res["repo_doc_digest"] = digest
            kids = load(out, "share-root").get("kids", [])
            res["tsctl_agent"] = kids[2] if len(kids) > 2 else ""
            res["tsctl_ctx"] = d.tsctl("ctx", res["tsctl_agent"]) if res["tsctl_agent"] else ""
        (out / "release").touch()
        res["task"] = d.wait_task(tid).get("state")
    usages = [u for p in sorted(out.glob("share-a-*.json")) for u in json.loads(p.read_text())["usage"]]
    res["hit"], res["prompt"] = hit_ratio(usages)
    if BACKEND["name"] == "vllm":
        after = vllm_prefix()
        res["hit"], res["prompt"] = after[0] - before[0], after[1] - before[1]  # 按块计
    res["hit_ratio"] = round(res["hit"] / res["prompt"], 4) if res["prompt"] else 0.0
    res["errors"] = errors(out)
    return res


def shared_refs(table: str) -> int:
    """从 tsctl ctx 的表里取共享段（仓库说明）的引用计数。段 ID 带元数据，不等于正文哈希，所以按种类找。"""
    lines = table.splitlines()
    head = next((ln.split() for ln in lines if ln.startswith("SEG")), [])
    if "KIND" not in head or "REFS" not in head:
        return -1
    for ln in lines:
        cols = ln.split()
        if len(cols) >= len(head) - 1 and cols[head.index("KIND")] == "shared":
            return int(cols[head.index("REFS")])
    return -1


def check1_2(base: Path) -> tuple[dict, dict]:
    stable = run_share(base, "stable", inspect=True)
    naive = run_share(base, "naive", inspect=False)
    ok1 = (
        stable["task"] == "DONE"
        and stable["blobs_repo_doc"] == 1
        and shared_refs(stable["tsctl_ctx"]) == 5
        and not stable["errors"]
    )
    ok2 = stable["task"] == naive["task"] == "DONE" and stable["hit_ratio"] > naive["hit_ratio"] + 0.1
    return (
        {"pass": ok1, "stable_run": {k: v for k, v in stable.items() if k not in ("hit", "prompt", "hit_ratio")}},
        {
            "pass": ok2,
            "stable": {"hit": stable["hit"], "prompt": stable["prompt"], "ratio": stable["hit_ratio"]},
            "naive": {"hit": naive["hit"], "prompt": naive["prompt"], "ratio": naive["hit_ratio"]},
            "errors": naive["errors"],
        },
    )


def task_agent(d: Daemon, tid: str) -> str:
    """等任务派生出 Agent，返回它的 ID。只读输入就在任务工作目录里，不用再分配（#8）。"""
    got: dict = {}

    def ready() -> bool:
        got.update(d.client.request("GET", f"/v1/tasks/{tid}"))
        return bool(got.get("agent_id"))

    wait_for(ready, 60, "任务派生 Agent")
    return got["agent_id"]


def check3(base: Path) -> dict:
    out = base / "swap"
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    log = out / "logs" / "test.log"  # 工作目录下的 logs/test.log，Agent 以这个逻辑路径读
    log.parent.mkdir()
    lines, size, i = [], 0, 0
    while size < 50 * 1024:
        i += 1
        s = f"line {i:04d}: test_case_{i % 37} PASSED in 0.{i % 97:02d}s  [worker gw{i % 4}]"
        lines.append(s)
        size += len(s) + 1
    log.write_text("\n".join(lines) + "\n", encoding="utf-8")
    with Daemon(base / "daemon-swap", {"layout": "stable", "swap_out": True, "compress": "off"}) as d:
        tid = d.submit("swap", "swap", out)
        agent = task_agent(d, tid)
        state = d.wait_agent(out, "swap", agent)
        task = d.wait_task(tid, timeout=15)
        recovered = d.client.request("GET", f"/v1/agents/{agent}")
    r = load(out, "swap")
    view = r.get("view", {})
    want = [s for s in lines[119:125]]
    ok = (
        not errors(out)
        and log.stat().st_size >= 50 * 1024
        and 0 < view.get("tokens", 10**9) < 2000
        and all(w in r.get("lines", "") for w in want)
    )
    return {
        "pass": bool(
            ok
            and state == "EXITED"
            and recovered.get("exit_reason") == "done"
            and task["state"] == "DONE"
            and task.get("agent_id") == agent
        ),
        "task_state": task["state"],
        "exit_reason": recovered.get("exit_reason"),
        "agent_state": state,
        "agent": agent,
        "log_bytes": log.stat().st_size,
        "view_tokens": view.get("tokens"),
        "stub": r.get("stub", "")[:400],
        "read_lines": r.get("lines", ""),
        "errors": errors(out),
    }


def check4(base: Path) -> dict:
    out = base / "budget"
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    step = out / "logs" / "step.txt"
    step.parent.mkdir()
    step.write_text("\n".join(f"row {i:03d}: value={i * 7 % 101} status=ok" for i in range(130)) + "\n")
    ctx = {"layout": "stable", "swap_out": True, "compress": "swap-drop", "budget": 8000}
    with Daemon(base / "daemon-budget", ctx) as d:
        tid = d.submit("budget", "budget", out)
        agent = task_agent(d, tid)
        state = d.wait_agent(out, "budget", agent)
        task = d.wait_task(tid, timeout=15)
        recovered = d.client.request("GET", f"/v1/agents/{agent}")
    r = load(out, "budget")
    steps = r.get("steps", [])
    peak = max((max(s["view_tokens"], s["after_tool"]) for s in steps), default=None)
    ok = not errors(out) and r.get("done") and len(steps) == 40 and peak is not None and peak <= 8000
    return {
        "pass": bool(
            ok
            and state == "EXITED"
            and recovered.get("exit_reason") == "done"
            and task["state"] == "DONE"
            and task.get("agent_id") == agent
        ),
        "task_state": task["state"],
        "exit_reason": recovered.get("exit_reason"),
        "agent_state": state,
        "agent": agent,
        "steps": len(steps),
        "per_step": [(s["step"], s["view_tokens"], s["after_tool"]) for s in steps],
        "peak_view_tokens": peak,
        "final": r.get("final"),
        "step_file_bytes": step.stat().st_size,
        "errors": errors(out),
    }


def check5(base: Path) -> dict:
    out = base / "private"
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    with Daemon(base / "daemon-private", {"layout": "stable", "swap_out": True, "compress": "off"}) as d:
        state = d.wait_task(d.submit("private", "private-root", out)).get("state")
    r = load(out, "private-child")
    st = r.get("status", {})
    ok = state == "DONE" and st and all(v == 403 for v in st.values())
    return {"pass": bool(ok), "task": state, "status": st, "errors": errors(out)}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--only", default="1,2,3,4,5")
    ap.add_argument("--out", default="/tmp/ch6")
    ap.add_argument("--backend", choices=["mock", "vllm"], default="mock", help="vllm：用真模型（主要给第 2 条）")
    ap.add_argument("--vllm-url", default="http://10.0.2.2:18000", help="vLLM 地址，不带 /v1（虚拟机里经宿主机转发）")
    a = ap.parse_args()
    BACKEND.update(name=a.backend, url=a.vllm_url.rstrip("/"))
    if os.geteuid() != 0:
        print("要 root：sudo .venv/bin/python bench/accept/ch6.py", file=sys.stderr)
        return 2
    base = Path(a.out)
    base.mkdir(parents=True, exist_ok=True)
    only = set(a.only.split(","))
    summary: dict = {"commit": os.environ.get("TIANSHU_GIT_COMMIT", ""), "backend": a.backend}
    if only & {"1", "2"}:
        summary["1"], summary["2"] = check1_2(base)
    if "3" in only:
        summary["3"] = check3(base)
    if "4" in only:
        summary["4"] = check4(base)
    if "5" in only:
        summary["5"] = check5(base)
    (base / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=1), encoding="utf-8")
    for k in sorted(x for x in summary if x.isdigit()):
        print(f"第 {k} 条：{'PASS' if summary[k]['pass'] else 'FAIL'}")
    print(f"详细结果：{base / 'summary.json'}")
    return 0 if all(summary[k]["pass"] for k in summary if k.isdigit()) else 1


if __name__ == "__main__":
    sys.exit(main())
