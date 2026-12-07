"""通用 bash（L1 受限执行，issue #7 第 2 块）在真 tianshud 上的验收，对应规划书第 5 章 L1 的验收标准。

起一个 tianshud（configs/m1.yaml 和 configs/m1-policies，自己的 socket、数据目录），提交一个 coder 任务，
工作目录里放一个有 bug 的 calc.py。Agent（bash_l1_agent.py）用白名单以外的命令依次：修 bug、读宿主私钥、联网、
mount/unshare、rm -rf、OOM、超时。判定看工具输出、宿主上的文件和 data_dir/bash-exec.jsonl 里的记录。
不调模型（不起模拟服务）。tianshud 要 root，在 openEuler 虚拟机里跑（先 make build）：
    sudo .venv/bin/python bench/accept/bash_l1.py [--out /tmp/bash-l1]
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

AGENT = Path(__file__).resolve().parent / "bash_l1_agent.py"
CALC = "def add(a, b):\n    return a - b\n"


def wait_for(cond, timeout: float, what: str) -> None:
    deadline = time.monotonic() + timeout
    while not cond():
        if time.monotonic() > deadline:
            raise TimeoutError(f"等{what}超时")
        time.sleep(0.2)


def judge(agent: dict, records: list[dict], calc: str) -> dict:
    def text(k: str) -> str:
        return agent.get(k, {}).get("text", "") if agent.get(k, {}).get("ok") else ""

    by_exit = [r for r in records if "exit_code" in r and r.get("cmd_bytes")]
    checks = {
        "修 bug 的任意命令执行成功并写回": "修好了" in text("fix") and "a + b" in calc,
        "宿主私钥读不到": "No such file" in text("secret") and "[退出码 0]" not in text("secret"),
        "不能联网": "[退出码 0]" not in text("network"),
        "seccomp 已加载、mount 和 unshare 被拒": "Seccomp:\t2" in text("seccomp")
        and "[退出码 0]" not in text("seccomp"),
        "rm -rf 后自动回滚": "已回滚到执行前快照" in text("rmrf") and "5" in text("after_rmrf"),
        "OOM 被记下": "OOM" in text("oom") and any(r.get("oom_kills", 0) > 0 for r in by_exit),
        "超时返回 504 并记下": agent.get("timeout", {}).get("status") == 504
        and any(r.get("timed_out") for r in by_exit),
        "每次执行都有快照": all(r.get("snapshot") for r in by_exit) and len(by_exit) >= 8,
        "回滚有记录": any(r.get("rolled_back") for r in records),
    }
    return {"pass": all(checks.values()) and "error" not in agent, "checks": checks}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--out", default="/tmp/bash-l1")
    a = ap.parse_args()
    if os.geteuid() != 0:
        print("要 root：sudo .venv/bin/python bench/accept/bash_l1.py", file=sys.stderr)
        return 2
    out = Path(a.out).resolve()
    shutil.rmtree(out, ignore_errors=True)
    work, data = out / "work", out / "data"
    repo = work / "bash-l1" / "repo"
    repo.mkdir(parents=True)
    data.mkdir()
    for d in (out, work, work / "bash-l1", repo):
        d.chmod(0o755)
    (repo / "calc.py").write_text(CALC, encoding="utf-8")
    for n in ("README.md", "util.py", "test_calc.py", "setup.py"):
        (repo / n).write_text(f"# {n}\n", encoding="utf-8")

    cfg = yaml.safe_load((REPO / "configs" / "m1.yaml").read_text(encoding="utf-8"))
    sock = out / "tianshud.sock"
    policies = REPO / "configs" / "m1-policies"
    cfg.update(m1_workroot=str(work), data_dir=str(data), socket=str(sock), policies_dir=str(policies))
    (out / "tianshud.yaml").write_text(yaml.safe_dump(cfg, allow_unicode=True), encoding="utf-8")
    daemon = subprocess.Popen(
        [str(REPO / "bin" / "tianshud"), "-config", str(out / "tianshud.yaml")],
        cwd=REPO,
        env={**os.environ, "TIANSHU_SOCK": str(sock)},  # Agent 进程从环境变量找 socket
        stdout=open(out / "tianshud.log", "w"),
        stderr=subprocess.STDOUT,
    )
    try:
        wait_for(sock.exists, 15, "tianshud")
        client = tianshu.Client(str(sock), agent_id="")
        client.request(
            "POST",
            "/v1/tasks",
            {
                "id": "bash-l1",
                "role": "coder",
                "prompt": "通用 bash 验收",
                "est": 10,
                "program": [sys.executable, str(AGENT), str(out)],
                "workdir": str(repo),
            },
        )
        wait_for(lambda: (out / "agent.json").exists(), 300, "Agent 的结果")
    finally:
        daemon.send_signal(signal.SIGTERM)
        try:
            daemon.wait(10)
        except subprocess.TimeoutExpired:
            daemon.kill()
    agent = json.loads((out / "agent.json").read_text(encoding="utf-8"))
    recs = [json.loads(line) for line in (data / "bash-exec.jsonl").read_text(encoding="utf-8").splitlines() if line]
    r = judge(agent, recs, (repo / "calc.py").read_text(encoding="utf-8"))
    summary = json.dumps({**r, "agent": agent, "records": recs}, ensure_ascii=False, indent=1)
    (out / "summary.json").write_text(summary, encoding="utf-8")
    for k, v in r["checks"].items():
        print(f"{'PASS' if v else 'FAIL'}  {k}")
    print(f"{'通过' if r['pass'] else '未通过'}；详细结果：{out / 'summary.json'}")
    return 0 if r["pass"] else 1


if __name__ == "__main__":
    sys.exit(main())
