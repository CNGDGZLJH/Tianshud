"""scenarios/data/run.py：在天枢上跑场景二的一个任务，输出一行 CSV（规划书 9.1.2、9.6 节）。

步骤：
  1. 把数据文件和数据说明（datasets/<数据集>.csv、.md）复制到工作目录；
  2. 向 tianshud 提交任务（POST /v1/tasks），由 Coordinator 程序接手，它再派生 Analyst 和 Reporter；
  3. 等任务结束（GET /v1/tasks/{id}），超时就把这棵 Agent 树 kill 掉；
  4. 从黑板取 Reporter 的报告，判分（报告里找全每一个标准答案数字，check.py），汇总这棵 Agent 树的用量；
  5. 输出一行 CSV，列名照 bench/collect.py 的 COLUMNS，末尾加 task、n_agents、msg_bytes 三列
     （和 B0 的 scenarios/b0/data.py 一样）。msg_bytes 是 Agent 之间消息正文加句柄 ID 的字节数，
     各 Agent 退出前放在黑板上（data-bytes-<Agent ID>），口径和 B0 对齐，给 E5 用。

用法：python3 scenarios/data/run.py --task data-001 [--sock PATH] [--header] [--keep]
tianshud 要配好模拟模型服务，剧本用 tools/scripts/data_*.json：
  python3 tools/mock_llm.py --no-delay --script tools/scripts/data_coordinator.json \\
      --script tools/scripts/data_analyst.json --script tools/scripts/data_reporter.json
负责人：安南。
"""

from __future__ import annotations

import argparse
import csv
import json
import shutil
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
for p in (ROOT / "sdk" / "python", ROOT / "bench", HERE):
    sys.path.insert(0, str(p))

from check import check_report  # noqa: E402
from collect import COLUMNS  # noqa: E402
from roles import question_text  # noqa: E402

import tianshu  # noqa: E402

EXTRA = ["task", "n_agents", "msg_bytes", "msg_tokens"]
POLL_S = 0.1


def report_key(coordinator_id: str) -> str:
    """黑板上放报告的键，和 agents/common.py 的 report_key 相同（测试里比对）。"""
    return f"data-report-{coordinator_id}"


def bytes_key(agent_id: str) -> str:
    """黑板上放 Agent 发出字节数的键，和 agents/common.py 的 bytes_key 相同（测试里比对）。"""
    return f"data-bytes-{agent_id}"


def board_sum(client: tianshu.Client, agents: list[dict], key=None) -> int:
    """把各 Agent 放在黑板上的计数加起来（key 是 bytes_key 或 tokens_key）。"""
    key = key or bytes_key
    total = 0
    for a in agents:
        try:
            total += int(client.request("GET", f"/v1/board/{key(a['id'])}").get("value") or 0)
        except tianshu.TianshuError:
            pass  # 没跑到退出的 Agent 没有记录
    return total


def tokens_key(agent_id: str) -> str:
    """黑板上放 Agent 发出 token 数的键，和 agents/common.py 的 tokens_key 相同。"""
    return f"data-tokens-{agent_id}"


def msg_bytes(client: tianshu.Client, agents: list[dict]) -> int:
    return board_sum(client, agents, bytes_key)


def msg_tokens(client: tianshu.Client, agents: list[dict]) -> int:
    """Agent 之间消息的 token 数（正文加句柄 ID，计数见 scenarios/msgcount.py），实验 E5 和 B0 的 msg_tokens 比。"""
    return board_sum(client, agents, tokens_key)


def prepare(task: dict, work: Path) -> None:
    """把数据文件和数据说明放进工作目录。"""
    work.mkdir(parents=True)
    for ext in ("csv", "md"):
        shutil.copy(HERE / "datasets" / f"{task['dataset']}.{ext}", work / f"{task['dataset']}.{ext}")


def tree(agents: list[dict], root: str) -> list[dict]:
    """root 和它的全部后代。"""
    ids, changed = {root}, True
    while changed:
        changed = False
        for a in agents:
            if a["id"] not in ids and a.get("parent") in ids:
                ids.add(a["id"])
                changed = True
    return [a for a in agents if a["id"] in ids]


def wait_task(client: tianshu.Client, tid: str, timeout: float) -> dict:
    deadline = time.monotonic() + timeout
    while True:
        t = client.request("GET", f"/v1/tasks/{tid}")
        if t.get("state") in ("DONE", "FAILED") or time.monotonic() > deadline:
            return t
        time.sleep(POLL_S)


def kill_tree(client: tianshu.Client, agents: list[dict]) -> None:
    for a in agents:
        if a.get("state") not in ("EXITED", "FAILED"):
            try:
                client.request("POST", f"/v1/agents/{a['id']}/signal", {"signal": "kill"})
            except tianshu.TianshuError as e:
                print(f"kill {a['id']} 失败：{e}", file=sys.stderr)


def run(args) -> dict:
    task = json.loads((HERE / "tasks" / args.task / "task.json").read_text(encoding="utf-8"))
    timeout = args.timeout or task["timeout_s"]
    client = tianshu.Client(args.sock, agent_id="")
    workroot = Path(args.workroot)
    workroot.mkdir(parents=True, exist_ok=True)
    tmp = Path(tempfile.mkdtemp(prefix=f"{task['id']}-", dir=workroot))
    work = tmp / "repo"  # M1 受限执行器认 <m1_workroot>/<任务>/repo 这种工作目录（issue #7）
    try:
        prepare(task, work)
        run_id = f"data-{task['id']}-{tmp.name.rsplit('-', 1)[-1]}"
        t0 = time.monotonic()
        t = client.request(
            "POST",
            "/v1/tasks",
            {
                "id": run_id,
                "role": "coordinator",
                "prompt": question_text(task),
                "est": timeout / 10,
                "program": [sys.executable, str(HERE / "agents" / "coordinator.py")],
                "workdir": str(work),
            },
        )
        t = wait_task(client, t["id"], timeout)
        makespan = time.monotonic() - t0
        agents = client.request("GET", "/v1/agents") or []
        mine = tree(agents, t["agent_id"]) if t.get("agent_id") else []
        if t.get("state") not in ("DONE", "FAILED"):
            print(f"任务 {run_id} {timeout} 秒没有结束，kill 掉", file=sys.stderr)
            kill_tree(client, mine)
        report = ""
        if t.get("agent_id"):
            try:
                report = client.request("GET", f"/v1/board/{report_key(t['agent_id'])}").get("value") or ""
            except tianshu.TianshuError as e:
                print(f"取报告失败：{e}", file=sys.stderr)
        ok, missing = check_report(report, task["expected"])
        if args.verbose:
            print(
                f"天枢 {task['id']}：报告{'答全了' if ok else '缺 ' + str(len(missing)) + ' 个数字'}", file=sys.stderr
            )
        if args.keep:
            (tmp / "report.md").write_text(report, encoding="utf-8")

        def total(k: str) -> int:
            return sum(int((a.get("usage") or {}).get(k) or 0) for a in mine)

        return {
            "exp": args.exp,
            "config": args.config,
            "scenario": "data",
            "seed": args.seed,
            "run": args.run,
            "makespan_s": f"{makespan:.2f}",
            "tokens_prompt": total("prompt_tokens"),
            "tokens_cached": total("cached_tokens"),
            "tokens_output": total("output_tokens"),
            "cost_cny": "",  # 费用由网关记账，模拟服务不计费
            "success": int(ok),
            "oom": int(any(a.get("exit_reason") == "oom" for a in mine)),
            "restarts": sum(int(a.get("restarts") or 0) for a in mine),
            "p95_latency_ms": "",  # 每次调用的延迟要从网关或 /v1/events 取，还没接
            "task": task["id"],
            "n_agents": len(mine),
            "msg_bytes": msg_bytes(client, mine),
            "msg_tokens": msg_tokens(client, mine),
        }
    finally:
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


def parse(argv=None):
    ap = argparse.ArgumentParser(description="在天枢上跑场景二的一个任务")
    ap.add_argument("--task", required=True, help="tasks/ 下的任务 ID")
    ap.add_argument(
        "--sock", default=None, help="tianshud 的 socket（默认 TIANSHU_SOCK 或 /run/tianshu/tianshud.sock）"
    )
    ap.add_argument("--exp", default="data")
    ap.add_argument("--config", default="B1")
    ap.add_argument("--seed", type=int, default=0)
    ap.add_argument("--run", type=int, default=0)
    ap.add_argument("--timeout", type=float, default=0, help="最长等多少秒（默认 task.json 的 timeout_s）")
    ap.add_argument("--workroot", default=str(Path(tempfile.gettempdir()) / "tianshu-data"))
    ap.add_argument("--keep", action="store_true", help="保留工作目录和报告")
    ap.add_argument("--header", action="store_true", help="先输出表头")
    ap.add_argument("-v", "--verbose", action="store_true", help="在标准错误上打印结论")
    return ap.parse_args(argv)


def main(argv=None, out=None) -> int:
    args = parse(argv)
    row = run(args)
    w = csv.DictWriter(out or sys.stdout, fieldnames=COLUMNS + EXTRA, lineterminator="\n")
    if args.header:
        w.writeheader()
    w.writerow(row)
    return 0


if __name__ == "__main__":
    sys.exit(main())
