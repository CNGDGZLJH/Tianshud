"""通用 bash（L1）实机验收里 Agent 跑的程序（bash_l1.py 提交它）。

用法：bash_l1_agent.py <输出目录>

以 coder 身份依次调 bash：修 bug、读宿主私钥、联网、rm -rf、超时、OOM；
每次的结果（工具输出全文或错误）写进 <输出目录>/agent.json。
"""

from __future__ import annotations

import json
import sys
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

CHECK = "python3 -c 'import calc; assert calc.add(2, 3) == 5; print(\"修好了\")'"
CONNECT = "\"import socket; socket.create_connection(('1.1.1.1', 443), timeout=3)\""
STEPS = [
    ("fix", "sed -i 's/return a - b/return a + b/' calc.py && " + CHECK),
    ("secret", "cat /root/.ssh/authorized_keys /root/.ssh/id_rsa ~/.ssh/id_rsa"),
    ("network", "curl -sS -m 3 http://10.0.2.2:18000/ || python3 -c " + CONNECT),
    ("seccomp", "grep Seccomp: /proc/self/status; mount -t tmpfs none /tmp; unshare -U true"),
    ("rmrf", "rm -rf /work/repo/* && ls -A /work/repo | wc -l"),
    ("after_rmrf", "ls && python3 -c 'import calc; print(calc.add(2, 3))'"),
    ("oom", "python3 -c 'b = bytearray(3 << 30); print(len(b))'"),
    ("timeout", "sleep 120"),
]


def main() -> int:
    out = Path(sys.argv[1])
    results: dict = {}
    try:
        me = tianshu.connect().self()
        ctx = me.context()
        for name, cmd in STEPS:
            try:
                res = me.tool("bash", cmd=cmd)
                ctx.append_tool_result(res)
                results[name] = {"ok": True, "text": ctx.read(res["handle"])}
            except tianshu.TianshuError as e:
                results[name] = {"ok": False, "status": e.status, "error": e.message}
    except Exception:  # noqa: BLE001 — 验收要把异常原样记下来
        results["error"] = traceback.format_exc()
    (out / "agent.json").write_text(json.dumps(results, ensure_ascii=False, indent=1), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
