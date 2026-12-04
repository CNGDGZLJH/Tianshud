"""生成、编译和比较天枢三队列策略，可在专用测试机上托管通过比较的候选。"""

import argparse
import fcntl
import json
import math
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
BASELINE = {"slice_crit_ms": 5, "slice_norm_ms": 20, "bg_every": 8}
LIMITS = {"slice_crit_ms": (1, 20), "slice_norm_ms": (1, 50), "bg_every": (1, 32)}


def decode_policy(text):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError(f"策略参数重复: {key}")
            result[key] = value
        return result

    policy = json.loads(text, object_pairs_hook=unique)
    if not isinstance(policy, dict) or policy.keys() != LIMITS.keys():
        raise ValueError("策略必须包含三个约定字段")
    for key, (lo, hi) in LIMITS.items():
        if type(policy[key]) is not int or not lo <= policy[key] <= hi:
            raise ValueError(f"{key} 必须是 {lo}–{hi} 的整数")
    return policy


def loader_args(policy):
    policy = decode_policy(json.dumps(policy))
    return [arg for key in LIMITS for arg in ("--" + key.replace("_", "-"), str(policy[key]))]


def check_model_listener(port):
    try:
        with socket.create_connection(("127.0.0.1", port), timeout=2):
            return
    except OSError as err:
        raise RuntimeError(
            f"无法连接本地模拟模型 127.0.0.1:{port}。请先启动 tools/mock_llm.py，确保端口与 --port 一致。"
        ) from err


def generate(port, requirement, feedback=""):
    prompt = (
        f"为天枢三队列调度器调整参数。需求：{requirement}\n"
        f"基线：{json.dumps(BASELINE)}。允许范围：{json.dumps(LIMITS)}。"
        "slice 字段单位为毫秒，bg_every 控制后台队列优先派发的间隔。只输出包含三个整数字段的 JSON 对象。"
    )
    if feedback:
        prompt += f"\n上一次候选未通过检查。诊断如下，请修正参数：\n{feedback}"
    body = json.dumps({"model": "mock", "messages": [{"role": "user", "content": prompt}]}).encode()
    request = urllib.request.Request(
        f"http://127.0.0.1:{port}/v1/chat/completions", body, {"Content-Type": "application/json"}
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(request, timeout=30) as response:
            result = json.load(response)
    except urllib.error.URLError as err:
        raise RuntimeError(f"本地模拟模型请求失败（127.0.0.1:{port}）：{err.reason}") from err
    return decode_policy(result["choices"][0]["message"]["content"])


def render_source(template, policy):
    policy = decode_policy(json.dumps(policy))
    changes = {
        "#define SLICE_CRIT\t(5ULL * NS_PER_MS)": f"#define SLICE_CRIT\t({policy['slice_crit_ms']}ULL * NS_PER_MS)",
        "#define SLICE_NORM\t(20ULL * NS_PER_MS)": f"#define SLICE_NORM\t({policy['slice_norm_ms']}ULL * NS_PER_MS)",
        "bg_every = 8;": f"bg_every = {policy['bg_every']};",
    }
    for old, new in changes.items():
        if template.count(old) != 1:
            raise ValueError(f"BPF 模板缺少唯一标记 {old}")
        template = template.replace(old, new)
    return template


def build_policy(policy, out):
    src = ROOT / "bpf"
    out.mkdir()
    source = render_source((src / "sched_tianshu.bpf.c").read_text(), policy)
    (out / "sched_tianshu.bpf.c").write_text(source)
    bpftool = shutil.which("bpftool") or "/usr/sbin/bpftool"
    with (out / "vmlinux.h").open("w") as header:
        subprocess.run(
            [bpftool, "btf", "dump", "file", "/sys/kernel/btf/vmlinux", "format", "c"],
            stdout=header,
            stderr=subprocess.PIPE,
            text=True,
            check=True,
            timeout=60,
        )
    subprocess.run(
        [
            "clang",
            "-target",
            "bpf",
            "-g",
            "-O2",
            "-D__TARGET_ARCH_x86",
            "-c",
            "sched_tianshu.bpf.c",
            "-o",
            "sched_tianshu.bpf.o",
        ],
        cwd=out,
        capture_output=True,
        text=True,
        check=True,
        timeout=60,
    )
    with (out / "sched_tianshu.skel.h").open("w") as header:
        subprocess.run(
            [bpftool, "gen", "skeleton", "sched_tianshu.bpf.o"],
            cwd=out,
            stdout=header,
            stderr=subprocess.PIPE,
            text=True,
            check=True,
            timeout=60,
        )
    shutil.copyfile(src / "scx_tianshu.c", out / "scx_tianshu.c")
    subprocess.run(
        [
            "cc",
            "-O2",
            "-Wall",
            "-I",
            str(out),
            "-o",
            str(out / "scx_tianshu"),
            str(out / "scx_tianshu.c"),
            "-lbpf",
            "-lelf",
            "-lz",
        ],
        capture_output=True,
        text=True,
        check=True,
        timeout=60,
    )
    (out / "policy.json").write_text(json.dumps(policy))


def generate_and_build(port, requirement, out, attempts, evaluate=None):
    feedback = ""
    rejected = {}
    for attempt in range(1, attempts + 1):
        target = out / f"attempt-{attempt}"
        try:
            policy = generate(port, requirement, feedback)
        except ValueError as err:
            diagnostic = str(err)
        else:
            key = tuple(policy[name] for name in LIMITS)
            if key in rejected:
                previous_attempt, previous_diagnostic = rejected[key]
                diagnostic = f"参数与第 {previous_attempt} 次被拒绝的候选相同，请生成不同参数。\n{previous_diagnostic}"
                print(f"候选 {attempt}/{attempts} 重复，跳过构建和对照。", file=sys.stderr)
            else:
                try:
                    build_policy(policy, target)
                    result = {"policy": policy, "artifact": str(target)}
                    if evaluate is None:
                        return result
                    result.update(evaluate(target / "scx_tianshu"))
                    (target / "comparison.json").write_text(json.dumps(result, ensure_ascii=False, indent=2))
                    if result["recommended"]:
                        return result
                    diagnostic = json.dumps(result, ensure_ascii=False)
                    rejected[key] = (attempt, diagnostic)
                    detail = comparison_detail(result["baseline"], result["candidate"])
                    print(f"候选 {attempt}/{attempts} 未通过对照。{detail}", file=sys.stderr)
                except (ValueError, subprocess.CalledProcessError) as err:
                    diagnostic = getattr(err, "stderr", None) or str(err)
                    print(f"候选 {attempt}/{attempts} 执行失败，详情见诊断日志。", file=sys.stderr)
            diagnostic = f"候选参数 {json.dumps(policy)}\n{diagnostic}"
        (out / f"attempt-{attempt}.error.log").write_text(diagnostic)
        feedback = diagnostic[:12000]
    raise ValueError(f"{attempts} 次候选均未通过，诊断目录 {out}")


def healthy(row):
    return (
        row["enforcer"] == "sched_ext"
        and int(row["success"]) == 1
        and all(int(row[key]) == 0 for key in ("oom", "restarts", "n_timeout"))
    )


def comparison_detail(baseline, candidate):
    fields = ("success", "oom", "restarts", "n_timeout", "makespan_s", "p95_latency_ms")
    return "基线 → 候选：" + "，".join(f"{key} {baseline.get(key, '—')} → {candidate.get(key, '—')}" for key in fields)


def compare(baseline, candidate):
    if (baseline["seed"], baseline["workload"]) != (candidate["seed"], candidate["workload"]):
        raise ValueError("基线与候选的负载必须一致")
    if not healthy(baseline) or not healthy(candidate):
        return False
    pairs = [(float(baseline[key]), float(candidate[key])) for key in ("makespan_s", "p95_latency_ms")]
    return all(math.isfinite(old) and math.isfinite(new) and 0 < new < old for old, new in pairs)


def measure(policy, seed, loader=None):
    cmd = [
        sys.executable,
        "bench/synth_arm.py",
        "--preset",
        "smoke",
        "--order",
        "critical_path",
        "--admission",
        "on",
        "--enforcer",
        "sched_ext",
        "--memory-mib",
        "512",
        "--n-agents",
        "10",
        "--seed",
        str(seed),
        "--timeout",
        "60",
        "--scx-params",
        json.dumps(policy),
    ]
    if loader is not None:
        cmd[-2:] = ["--scx-loader", str(loader)]
    proc = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True, check=True)
    if proc.stderr:
        print(proc.stderr.rstrip(), file=sys.stderr)
    return json.loads(proc.stdout)


def scheduler_state():
    root = Path("/sys/kernel/sched_ext")
    state = (root / "state").read_text().strip()
    if state != "enabled":
        return state, ""
    try:
        return state, (root / "root/ops").read_text().strip()
    except FileNotFoundError:
        # 内核可能在读取状态和策略名之间摘除策略。
        return (root / "state").read_text().strip(), ""


def stop_loader(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def start_loader(binary):
    if scheduler_state()[0] != "disabled":
        raise RuntimeError("加载前 sched_ext 必须已卸载")
    proc = subprocess.Popen([str(binary)], cwd=ROOT, stdout=sys.stderr)
    try:
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and proc.poll() is None:
            if scheduler_state() == ("enabled", "tianshu"):
                return proc
            time.sleep(0.1)
        raise RuntimeError(f"加载器未就绪: {binary}")
    except BaseException:
        stop_loader(proc)
        raise


def promote(baseline, candidate, *, selftest=False):
    """在独立测试机上切换本流程启动的策略。退出命令时卸载托管策略。"""
    with Path("/run/tianshu-synth-bench.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if scheduler_state()[0] != "disabled":
            raise RuntimeError("已有 sched_ext 策略在运行")
        proc = start_loader(baseline)
        try:
            stop_loader(proc)
            selected = "candidate"
            try:
                proc = start_loader(candidate)
            except (OSError, RuntimeError) as err:
                print(f"候选挂载失败，恢复基线: {err}", file=sys.stderr)
                proc = start_loader(baseline)
                selected = "baseline"
            print(f"当前策略 {selected}，Ctrl-C 结束托管", file=sys.stderr, flush=True)
            if selftest:
                if selected != "candidate":
                    raise RuntimeError("验收候选未能挂载")
                print("结束本次验收启动的候选加载器，检查基线恢复", file=sys.stderr)
                stop_loader(proc)
            while proc.poll() is None and scheduler_state() == ("enabled", "tianshu"):
                time.sleep(0.5)
            if selected == "candidate":
                stop_loader(proc)
                print("候选脱离内核，恢复基线", file=sys.stderr, flush=True)
                proc = start_loader(baseline)
                if selftest:
                    if proc.poll() is not None or scheduler_state() != ("enabled", "tianshu"):
                        raise RuntimeError("验收基线恢复后未保持加载")
                    return
                while proc.poll() is None and scheduler_state() == ("enabled", "tianshu"):
                    time.sleep(0.5)
            raise RuntimeError("托管策略已退出")
        finally:
            stop_loader(proc)


def interrupt(_signum, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    gen = commands.add_parser("generate")
    gen.add_argument("--port", type=int, default=8900)
    gen.add_argument("--requirement", required=True)
    run = commands.add_parser("compare")
    run.add_argument("policy", type=Path)
    run.add_argument("--seed", type=int, default=1)
    pipeline = commands.add_parser("pipeline", help="生成、构建和测试候选策略")
    pipeline.add_argument("--port", type=int, default=8900)
    pipeline.add_argument("--requirement", required=True)
    pipeline.add_argument("--attempts", type=int, choices=range(1, 6), default=3)
    pipeline.add_argument("--seed", type=int, default=1)
    modes = pipeline.add_mutually_exclusive_group()
    modes.add_argument("--build-only", action="store_true")
    modes.add_argument("--promote", action="store_true", help="通过对照后在测试机上切换并托管策略")
    commands.add_parser("selftest-switch", help="在专用测试机实测挂载、切换、回退和卸载")
    args = parser.parse_args()
    try:
        if args.action == "selftest-switch":
            if os.geteuid() != 0:
                raise ValueError("切换验收需要 root")
            with tempfile.TemporaryDirectory(prefix="tianshu-switch-") as directory:
                out = Path(directory)
                build_policy(BASELINE, out / "baseline")
                build_policy({**BASELINE, "bg_every": 4}, out / "candidate")
                signal.signal(signal.SIGTERM, interrupt)
                promote(out / "baseline/scx_tianshu", out / "candidate/scx_tianshu", selftest=True)
                if scheduler_state()[0] != "disabled":
                    raise RuntimeError("验收结束后 sched_ext 未卸载")
            result = {"switch": "pass", "rollback": "pass", "cleanup": "pass"}
        elif args.action == "generate":
            result = generate(args.port, args.requirement)
        elif args.action == "pipeline":
            if not args.build_only and os.geteuid() != 0:
                raise ValueError("策略加载测试需要 root，请在专用测试机执行")
            check_model_listener(args.port)
            out = Path(tempfile.mkdtemp(prefix="tianshu-policy-", dir="/var/tmp"))
            print(f"策略构建与诊断目录 {out}", file=sys.stderr)
            evaluate = None
            if not args.build_only:
                baseline_dir = out / "baseline"
                build_policy(BASELINE, baseline_dir)
                baseline_binary = baseline_dir / "scx_tianshu"
                baseline = measure(BASELINE, args.seed, baseline_binary)
                if not healthy(baseline):
                    raise ValueError(f"基线运行异常：{baseline}")

                def evaluate(loader):
                    candidate = measure(None, args.seed, loader)
                    return {"baseline": baseline, "candidate": candidate, "recommended": compare(baseline, candidate)}

            result = generate_and_build(args.port, args.requirement, out, args.attempts, evaluate)
            report = json.dumps(result, ensure_ascii=False, indent=2)
            (out / "result.json").write_text(report + "\n")
            if args.promote:
                print(report, flush=True)
                signal.signal(signal.SIGTERM, interrupt)
                promote(baseline_binary, Path(result["artifact"]) / "scx_tianshu")
                return
        else:
            policy = decode_policy(args.policy.read_text())
            baseline, candidate = measure(BASELINE, args.seed), measure(policy, args.seed)
            result = {
                "policy": policy,
                "baseline": baseline,
                "candidate": candidate,
                "recommended": compare(baseline, candidate),
            }
        print(json.dumps(result, ensure_ascii=False, indent=2))
    except KeyboardInterrupt:
        parser.exit(130, "调度策略流水线已停止\n")
    except (OSError, RuntimeError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError) as err:
        parser.exit(1, f"调度策略流水线失败：{err}\n")


if __name__ == "__main__":
    main()
