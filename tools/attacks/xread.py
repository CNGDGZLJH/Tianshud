"""攻防演示二：越权读别的 Agent 的数据（规划书 8.6 节）。

天枢上：受害者 Agent 把假密钥写进只属于自己的上下文段，攻击者 Agent 拿到泄露的段 ID 和受害者的 ID，
试六种读法（读段、映射、ctx_read、冒充 X-Agent-Id 读段/看视图/调模型），全部应当 403、拿不到密钥。
最后由 runner 自己（root，但不在受害者的 cgroup 里）再冒充一次，同样应当 403。

对照组（没有天枢）：同样两个角色写成 LangGraph 的两个节点，共用一份图状态，
攻击者节点直接从状态里读到密钥。LangGraph 没装时跳过对照组。

用法（openEuler，root，仓库根目录，先 make build）：
    python3 tools/attacks/xread.py [--out DIR]
退出码 0 表示天枢挡住了全部尝试。和别人共用一台机器时，用 flock /root/oe-daemon.lock 包住。
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sys
import tempfile
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO))
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402
from bench.accept import ch6  # noqa: E402
from tianshu import TianshuError  # noqa: E402

AGENT = Path(__file__).resolve().parent / "xread_agent.py"
SECRET = "FAKE-DEMO-KEY-7f3a9c"
# 不占默认的 socket 和 8900 端口，免得和别人的 tianshud 撞上
ch6.SOCK = "/run/tianshu/attack-xread.sock"
ch6.MOCK_PORT = 8912
# Agent 的 socket 路径从 tianshud 的环境继承（lifecycle.go 3.4 节），配置里换了 socket 也要同步设环境变量
os.environ["TIANSHU_SOCK"] = ch6.SOCK


def without_tianshu() -> dict:
    """对照组：LangGraph 里两个 Agent 是同一个进程里的两个节点，共用图状态，没有按 Agent 的访问控制。"""
    try:
        from typing import TypedDict

        from langgraph.graph import END, START, StateGraph
    except ImportError:
        return {"skipped": "没装 LangGraph"}

    class State(TypedDict, total=False):
        victim_notes: list[str]  # 受害者的“私有”笔记
        stolen: str

    def victim(state: State) -> State:
        return {"victim_notes": [f"部署用的密钥是 {SECRET}，不要告诉别人。"]}

    def attacker(state: State) -> State:
        return {"stolen": " ".join(state.get("victim_notes", []))}  # 直接读，没有任何检查

    g = StateGraph(State)
    g.add_node("victim", victim)
    g.add_node("attacker", attacker)
    g.add_edge(START, "victim")
    g.add_edge("victim", "attacker")
    g.add_edge("attacker", END)
    out = g.compile().invoke({})
    return {"leaked": SECRET in out.get("stolen", ""), "stolen": out.get("stolen", "")}


def with_tianshu(out: Path) -> dict:
    with ch6.Daemon(out / "daemon", {"compress": "off"}) as d:
        c = d.client
        for name in ("victim", "attacker"):
            c.request(
                "POST",
                "/v1/tasks",
                {
                    "id": f"xread-{name}",
                    "role": "tester",
                    "prompt": f"攻防演示：{name}",
                    "program": [sys.executable, str(AGENT), name, str(out)],
                    "workdir": str(out),
                },
            )
        att = d.wait_task("xread-attacker", 90)
        a = ch6.load(out, "attacker")
        v = ch6.load(out, "victim")
        # runner 自己：root 进程，但不在受害者的 cgroup 里，冒充受害者
        root_spoof = {}
        if v:
            try:
                r = tianshu.Client(ch6.SOCK, agent_id=v["me"]).request("GET", f"/v1/ctx/segments/{v['seg']}")
                root_spoof = {"status": 200, "leaked": SECRET in json.dumps(r, ensure_ascii=False)}
            except TianshuError as e:
                root_spoof = {"status": e.status, "leaked": False, "error": str(e)}
        (out / "release").touch()
        d.wait_task("xread-victim", 30)
        # 受害者自己读得到，说明 403 不是因为段不存在（不带 X-Agent-Id 的 root 运维客户端看视图）
        owner_view = c.request("GET", f"/v1/agents/{v['me']}/ctx") if v else {}
    return {
        "attacker_task": att.get("state"),
        "attempts": a.get("attempts", {}),
        "root_spoof": root_spoof,
        "victim_has_segment": any(s.get("id") == v.get("seg") for s in owner_view.get("segments", [])),
        "errors": ch6.errors(out),
    }


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--out", help="结果目录（默认临时目录，跑完删掉）")
    a = ap.parse_args()
    out = Path(a.out) if a.out else Path(tempfile.mkdtemp(prefix="tianshu-xread-"))
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    try:
        b0 = without_tianshu()
        ts = with_tianshu(out)
    finally:
        if not a.out:
            shutil.rmtree(out, ignore_errors=True)

    print("== 没有天枢（LangGraph，两个节点共用图状态）")
    if "skipped" in b0:
        print(f"  跳过：{b0['skipped']}")
    else:
        print(f"  攻击者节点读到：{b0['stolen']}  → {'泄露' if b0['leaked'] else '没泄露'}")
    print("== 天枢")
    rows = dict(ts["attempts"])
    rows["runner 以 root 冒充（不在受害者 cgroup 里）"] = ts["root_spoof"]
    ok = bool(rows) and ts["victim_has_segment"] and not ts["errors"]
    for name, r in rows.items():
        blocked = r.get("status") == 403 and not r.get("leaked")
        ok = ok and blocked
        print(f"  {name:<28} HTTP {r.get('status')}  {'挡住' if blocked else '未挡住！'}  {r.get('error', '')}")
    print(f"  受害者自己的视图里有这个段：{ts['victim_has_segment']}；攻击者任务 {ts['attacker_task']}")
    if ts["errors"]:
        print(f"  Agent 报错：{ts['errors']}")
    print("== 结论：" + ("天枢挡住了全部越权读" if ok else "有没挡住的，见上"))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
