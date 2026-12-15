"""bench/arm.py：E2、E5 的一次运行：起模拟服务（和需要的 tianshud），跑一个场景任务，输出一行 CSV。

bench/run.py 按 experiments/E2.yaml、E5.yaml 的 grid 调它，每次运行都重新起模拟服务和 tianshud，
前缀缓存、上下文段、总线都从空的开始，几次运行之间互不影响。

    sudo .venv/bin/python bench/arm.py --scenario data --task data-001 --arm stable --seed 1 --run 0 --header

几档（规划书 9.3 节 E2 的消融顺序，每档在上一档的基础上多开一项）：

    B0        LangGraph 版（scenarios/b0），模型直连模拟服务，没有天枢的任何机制
    share     天枢：引用共享（句柄传递、正文去重），关掉稳定前缀、换出、压缩、亲和
    stable    再开稳定前缀布局
    swap      再开工具结果换出和超预算压缩（swap-drop，预算 --budget）
    affinity  再开网关的缓存亲和出队

模拟服务开模拟延迟（预填按未命中的 token 计时），前缀缓存给一个 LRU 容量（--cache-blocks），
不然缓存永远不淘汰，亲和一档看不出差别。几档的模拟服务参数、后端并发上限都一样（B0 也用 --inflight）。

正式 E2 用真模型（第 10 章 10.6 节）：--backend vllm --base-url http://10.0.2.2:18000/v1，不起模拟服务，
天枢网关和 B0 都直连这个地址。vLLM 要用 V0 引擎起（VLLM_USE_V1=0），0.8.5 的 V1 引擎不在 usage 里回报
缓存命中（docs/notes/2026-12-11-E2-token差.md）。

E7 的场景级开销（experiments/E7-scene.yaml）：--probes on 时先 `tsbpf load` 加载 eBPF 探针和 LSM，
tianshud 带 TIANSHU_BPF_PIN 起来，Agent 的 cgroup 自动受管；off 不加载。配 --no-delay 让模拟服务不模拟延迟，
总时间主要是 tianshud、沙箱和工具进程，探针的开销才显得出来。
tianshud 要 root（/run/tianshu 下的套接字），在 openEuler 虚拟机里跑。
"""

from __future__ import annotations

import argparse
import csv
import io
import os
import signal
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parent.parent
SOCK = "/run/tianshu/tianshud.sock"
BPF_PIN = "/sys/fs/bpf/tianshu-arm"
MOCK_PORT = 8900

ARMS = {
    "share": {"layout": "naive", "swap_out": False, "compress": "off", "affinity": 0},
    "stable": {"layout": "stable", "swap_out": False, "compress": "off", "affinity": 0},
    "swap": {"layout": "stable", "swap_out": True, "compress": "swap-drop", "affinity": 0},
    "affinity": {"layout": "stable", "swap_out": True, "compress": "swap-drop", "affinity": 1},
}
SCRIPTS = {
    "swe": ["swe_planner", "swe_coder", "swe_tester", "swe_reviewer"],
    "data": ["data_coordinator", "data_analyst", "data_reporter"],
}


def wait_for(check, timeout=15.0, what=""):
    end = time.time() + timeout
    while time.time() < end:
        if check():
            return
        time.sleep(0.1)
    raise RuntimeError(f"等 {what} 超时")


def mock_up() -> bool:
    try:
        urllib.request.urlopen(f"http://127.0.0.1:{MOCK_PORT}/v1/models", timeout=1)
        return True
    except OSError as e:
        return getattr(e, "code", None) is not None  # 有 HTTP 响应（哪怕 404）就算起来了


def stop(p: subprocess.Popen | None):
    if p and p.poll() is None:
        p.send_signal(signal.SIGTERM)
        try:
            p.wait(5)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()


def daemon_config(
    arm: str, budget: int, inflight: int, data_dir: str, workroot: str, backend: str = "mock", base_url: str = ""
) -> dict:
    """以 configs/m1.yaml 为底（M1 受限执行器和它的能力表），叠上这一档的上下文开关。

    12.10 起不再用 dev.yaml：dev.yaml 是正式能力表，coder 的 bash 要在 L3 里跑，没配 L3 的机器上
    「执行器未就绪」，场景一在天枢各档一律失败；场景二 Analyst 的 bash 同理。B0 不经过 tianshud，不受影响。
    """
    cfg = yaml.safe_load((REPO / "configs" / "m1.yaml").read_text(encoding="utf-8"))
    a = ARMS[arm]
    cfg["data_dir"] = data_dir
    cfg["m1_workroot"] = workroot
    cfg["socket"] = SOCK
    ctx = cfg.setdefault("context", {})
    ctx.update(layout=a["layout"], swap_out=a["swap_out"], compress=a["compress"])
    ctx["budget"] = budget if a["compress"] != "off" else 0
    if backend != "mock":
        # m1.yaml 只有模拟后端：真模型的后端定义取 dev.yaml 里同名的那一个，只换地址
        dev = yaml.safe_load((REPO / "configs" / "dev.yaml").read_text(encoding="utf-8"))
        b = next(x for x in dev["gateway"]["backends"] if x["name"] == backend)
        if base_url:
            b["base_url"] = base_url
        cfg["gateway"]["backends"] = [b]
    for b in cfg["gateway"]["backends"]:
        if b["name"] == backend:
            b["affinity_window"] = a["affinity"]
            b["max_inflight"] = inflight
    cfg["gateway"]["default"] = backend
    return cfg


def add_bytes(out: str) -> str:
    """E5 的画图脚本读 bytes、tokens 两列：照抄场景输出的 msg_bytes、msg_tokens（Agent 之间消息正文加句柄的
    字节数和 token 数）。"""
    rows = list(csv.reader(io.StringIO(out)))
    if not rows or "msg_bytes" not in rows[0]:
        return out
    pairs = [
        (rows[0].index(src), dst) for src, dst in (("msg_bytes", "bytes"), ("msg_tokens", "tokens")) if src in rows[0]
    ]
    buf = io.StringIO()
    w = csv.writer(buf, lineterminator="\n")
    w.writerow([*rows[0], *(dst for _, dst in pairs)])
    for r in rows[1:]:
        w.writerow([*r, *(r[i] if i < len(r) else "" for i, _ in pairs)])
    return buf.getvalue()


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--scenario", choices=sorted(SCRIPTS), help="省略时按任务名判断：data-* 是场景二，其余是场景一")
    ap.add_argument("--task", required=True)
    ap.add_argument("--arm", choices=["B0", *ARMS], required=True)
    ap.add_argument("--exp", default="E2")
    ap.add_argument("--seed", type=int, default=0)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--budget", type=int, default=8000, help="swap、affinity 两档的视图预算（token）")
    ap.add_argument("--inflight", type=int, default=2, help="模拟服务后端的并发上限（几档相同）")
    ap.add_argument("--cache-blocks", type=int, default=400, help="模拟服务前缀缓存的容量（块，每块 128 字符）")
    ap.add_argument(
        "--backend", default="mock", help="mock（默认，起模拟服务）或 configs/dev.yaml 里的真模型后端名，如 vllm"
    )
    ap.add_argument("--base-url", default="", help="真模型后端的地址，如 http://10.0.2.2:18000/v1")
    ap.add_argument("--probes", choices=["off", "on"], default="off", help="E7：是否加载 eBPF 探针（只对天枢各档）")
    ap.add_argument("--label", default="", help="CSV 的 config 列写什么（默认档名；E7 写 probe-off、probe-on）")
    ap.add_argument("--no-delay", action="store_true", help="模拟服务不模拟延迟（E7 用）")
    ap.add_argument("--header", action="store_true")
    a = ap.parse_args()
    a.scenario = a.scenario or ("data" if a.task.startswith("data-") else "swe")

    py = sys.executable
    logs = Path(tempfile.mkdtemp(prefix="arm-"))
    mock_cmd = [py, "tools/mock_llm.py", "--port", str(MOCK_PORT), "--cache-blocks", str(a.cache_blocks)]
    if a.no_delay:
        mock_cmd.append("--no-delay")
    for s in SCRIPTS[a.scenario]:
        mock_cmd += ["--script", f"tools/scripts/{s}.json"]
    mock = daemon = None
    probes_loaded = False
    try:
        if a.backend == "mock":
            mock = subprocess.Popen(mock_cmd, cwd=REPO, stdout=open(logs / "mock.log", "w"), stderr=subprocess.STDOUT)
            wait_for(mock_up, what="模拟服务")
        common = [
            "--task",
            a.task,
            "--exp",
            a.exp,
            "--config",
            a.label or a.arm,
            "--seed",
            str(a.seed),
            "--run",
            str(a.run),
        ]
        if a.header:
            common.append("--header")
        if a.arm == "B0":
            script = "scenarios/b0/swe.py" if a.scenario == "swe" else "scenarios/b0/data.py"
            cmd = [py, script, "--backend", a.backend, "--max-inflight", str(a.inflight), *common]
            if a.base_url:
                cmd += ["--base-url", a.base_url]
            if a.scenario == "data":
                cmd += ["--max-concurrency", "5"]
            env = dict(os.environ)
        else:
            cfg_path = logs / "tianshud.yaml"
            cfg_path.write_text(
                yaml.safe_dump(
                    daemon_config(
                        a.arm, a.budget, a.inflight, str(logs / "data"), str(logs / "work"), a.backend, a.base_url
                    ),
                    allow_unicode=True,
                ),
                encoding="utf-8",
            )
            Path(SOCK).parent.mkdir(parents=True, exist_ok=True)
            Path(SOCK).unlink(missing_ok=True)
            denv = dict(os.environ)
            if a.probes == "on":
                subprocess.run(["bin/tsbpf", "-pin", BPF_PIN, "unload"], cwd=REPO, capture_output=True)
                subprocess.run(["bin/tsbpf", "-pin", BPF_PIN, "load"], cwd=REPO, check=True, capture_output=True)
                probes_loaded = True
                denv["TIANSHU_BPF_PIN"] = BPF_PIN
            daemon = subprocess.Popen(
                ["bin/tianshud", "-config", str(cfg_path)],
                cwd=REPO,
                env=denv,
                stdout=open(logs / "tianshud.log", "w"),
                stderr=subprocess.STDOUT,
            )
            wait_for(lambda: Path(SOCK).exists(), what="tianshud")
            cmd = [py, f"scenarios/{a.scenario}/run.py", *common, "--workroot", str(logs / "work")]
            env = dict(os.environ, TIANSHU_SOCK=SOCK)
        r = subprocess.run(cmd, cwd=REPO, env=env, capture_output=True, text=True)
        (logs / "scenario.err").write_text(r.stderr, encoding="utf-8")
        sys.stdout.write(add_bytes(r.stdout))
        print(f"arm.py 日志：{logs}", file=sys.stderr)
        return r.returncode
    finally:
        stop(daemon)
        stop(mock)
        if probes_loaded:
            subprocess.run(["bin/tsbpf", "-pin", BPF_PIN, "unload"], cwd=REPO, capture_output=True)


if __name__ == "__main__":
    sys.exit(main())
