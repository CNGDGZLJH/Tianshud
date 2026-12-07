"""L3 的端到端验收（第 5 章验收第 4、6 条）：真 tianshud 打开 l3 快照池，coder Agent 经 SDK 调 bash。

    sudo python3 scripts/l3-accept.py --firecracker … --kernel … --rootfs …

检查：bash 在 microVM 里执行（uname 是 guest 内核）、工作目录被拷进 /work/repo、pytest 通过；
每次 bash 前都打快照，但每台 VM 只留 keep_snapshots 个；Agent 退出后它的 VM 被回收。
用独立的 socket、数据目录和模拟服务端口；和别人共用机器时用 flock /root/oe-daemon.lock 包住。
"""

from __future__ import annotations

import argparse
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO / "sdk" / "python"))
import tianshu  # noqa: E402

CALC = "def add(a, b):\n    return a + b\n"
TEST = "from calc import add\n\n\ndef test_add():\n    assert add(2, 3) == 5\n"


def agent(out: Path) -> None:
    """由 tianshud 启动的 coder：调 4 次 bash，把结果写到 out/agent.json。"""
    me = tianshu.connect().self()
    res = []
    for cmd in [
        "uname -r; pwd; ls",
        "python3 -m pytest -q -p no:cacheprovider",
        "echo 1 > scratch.txt; ls",
        "rm -rf /work/repo/*; ls -A /work/repo | wc -l",
    ]:
        try:
            h = me.tool("bash", cmd=cmd)["handle"]
            me.context().map([h])  # 工具结果段归调用方，映射进自己的视图才能读
            seg = me.client.request("GET", f"/v1/ctx/segments/{h}")
            res.append({"cmd": cmd, "status": 200, "out": seg["content"]})
        except tianshu.TianshuError as e:
            res.append({"cmd": cmd, "status": e.status, "error": str(e)})
    (out / "agent.json").write_text(json.dumps(res, ensure_ascii=False, indent=1), encoding="utf-8")
    for _ in range(300):  # 等 runner 数完快照再退出（退出后 VM 会被回收）
        if (out / "release").exists():
            break
        time.sleep(0.1)


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--agent", help=argparse.SUPPRESS)
    ap.add_argument("--firecracker")
    ap.add_argument("--kernel")
    ap.add_argument("--rootfs")
    a = ap.parse_args()
    if a.agent:
        agent(Path(a.agent))
        return 0
    out = Path(tempfile.mkdtemp(prefix="tianshu-l3-", dir="/var/tmp"))
    work = out / "work"
    work.mkdir()
    (work / "calc.py").write_text(CALC)
    (work / "test_calc.py").write_text(TEST)
    port = free_port()
    cfg = (REPO / "configs" / "dev.yaml").read_text(encoding="utf-8")
    cfg = re.sub(r"(?m)^data_dir:.*$", f"data_dir: {out / 'data'}", cfg).replace("127.0.0.1:8900", f"127.0.0.1:{port}")
    cfg += (
        f"\nl3:\n  firecracker: {a.firecracker}\n  kernel: {a.kernel}\n  rootfs: {a.rootfs}\n"
        "  pool_size: 2\n  keep_snapshots: 2\n"
    )
    (out / "config.yaml").write_text(cfg, encoding="utf-8")
    sock = str(out / "daemon.sock")
    os.environ["TIANSHU_SOCK"] = sock
    mock = subprocess.Popen([sys.executable, "tools/mock_llm.py", "--no-delay", "--port", str(port)], cwd=REPO)
    log = open(out / "tianshud.log", "w")
    d = subprocess.Popen(
        [str(REPO / "bin" / "tianshud"), "-config", str(out / "config.yaml")], cwd=REPO, stdout=log, stderr=log
    )
    ok = False
    try:
        for _ in range(300):
            if Path(sock).exists():
                break
            time.sleep(0.1)
        c = tianshu.Client(sock, agent_id="")
        c.request(
            "POST",
            "/v1/tasks",
            {
                "id": "l3-accept",
                "role": "coder",
                "prompt": "L3 验收",
                "program": [sys.executable, str(Path(__file__).resolve()), "--agent", str(out)],
                "workdir": str(work),
            },
        )
        for _ in range(600):
            if (out / "agent.json").exists():
                break
            time.sleep(0.1)
        res = json.loads((out / "agent.json").read_text())
        for r in res:
            print(f"$ {r['cmd']}\n  HTTP {r['status']}  {(r.get('out') or r.get('error', '')).strip()}")
        l3 = out / "data" / "l3"
        snaps = sorted(p for p in l3.rglob("snapshot-*") if p.parent.name == "snapshots")
        print(f"执行前快照现存 {len(snaps)} 个（keep_snapshots=2）：{[str(p.relative_to(l3)) for p in snaps]}")
        (out / "release").touch()
        ok = (
            all(r["status"] == 200 for r in res)
            and ".oe2403" not in res[0]["out"]
            and "calc.py" in res[0]["out"]
            and "1 passed" in res[1]["out"]
            and len(snaps) == 2
        )
        print(f"宿主工作目录 {work} 完好：{sorted(p.name for p in work.iterdir())}")
        ok = ok and (work / "calc.py").read_text() == CALC
        vm_dir = snaps[0].parents[1] if snaps else None
        for _ in range(150):  # Agent 退出后 5 秒一轮回收
            if vm_dir is None or not vm_dir.exists():
                break
            time.sleep(0.1)
        reaped = vm_dir is not None and not vm_dir.exists()
        print(f"Agent 退出后它的 microVM 被回收：{reaped}")
        ok = ok and reaped
    finally:
        d.terminate()
        d.wait(30)
        mock.terminate()
        mock.wait(5)
        if ok:
            subprocess.run(["rm", "-rf", str(out)], check=False)
        else:
            print(f"保留现场 {out}，tianshud 日志最后几行：")
            print("".join((out / "tianshud.log").read_text(errors="replace").splitlines(True)[-15:]))
    print("== L3 端到端验收：" + ("通过" if ok else "失败"))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
