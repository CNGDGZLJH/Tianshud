"""L3 快照池实机验收里 Agent 跑的程序（scripts/l3-accept.sh 提交它）。

用法：l3_agent.py <结果文件> full|one

以 coder 身份调 bash（能力表里 bash 是 L3，命令在 microVM 里执行）：
- full：看内核和宿主文件是否可见，在 VM 里写一个小项目跑 pytest，再 rm -rf /，最后再跑一次 pytest；
- one：只调一次 bash（连续申请 20 个 L3 沙箱时用）。
每步的结果（工具输出全文或错误）写进结果文件。
"""

from __future__ import annotations

import json
import sys
import time
import traceback
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "sdk" / "python"))

import tianshu  # noqa: E402

PROJECT = r"""
mkdir -p calc tests
cat > calc/__init__.py <<'EOF'
def add(a, b):
    return a + b
EOF
cat > calc/mul.py <<'EOF'
def mul(a, b):
    return a * b
EOF
cat > tests/test_add.py <<'EOF'
from calc import add
def test_add():
    assert add(2, 3) == 5
EOF
cat > tests/test_mul.py <<'EOF'
from calc.mul import mul
def test_mul():
    assert mul(4, 5) == 20
EOF
touch tests/__init__.py README
python3 -m pytest -q -p no:cacheprovider 2>&1 | tail -3
"""

STEPS = {
    "full": [
        (
            "where",
            "uname -r; grep -c hypervisor /proc/cpuinfo; "
            "ls /root/.ssh 2>&1 | head -1; ls /run/tianshu 2>&1 | head -1",
        ),
        ("pytest", PROJECT),
        (
            "rmrf",
            "rm -rf --no-preserve-root / 2>/dev/null; "
            'echo "rm 之后 /work/repo 还剩 $(ls -A /work/repo 2>/dev/null | wc -l) 项"',
        ),
        ("after_rmrf", "ls; python3 -m pytest -q -p no:cacheprovider 2>&1 | tail -1"),
    ],
    "one": [("uname", "uname -r")],
}


def call(me, cmd: str) -> dict:
    # lifecycle.Spawn 先启动进程、后写 ACB，Agent 起得快时第一次调用会被当成「不属于活动 Agent」（403）。
    # 这是派生流程里的竞争（不属于 L3），这里只在这种 403 上短暂重试，次数记进结果。
    for i in range(20):
        try:
            return me.tool("bash", cmd=cmd)
        except tianshu.TianshuError as e:
            if e.status != 403 or "活动 Agent" not in e.message or i == 19:
                raise
            call.retries += 1
            time.sleep(0.1)
    raise AssertionError("unreachable")


call.retries = 0


def main() -> int:
    out = Path(sys.argv[1])
    results: dict = {}
    try:
        me = tianshu.connect().self()
        ctx = me.context()
        for name, cmd in STEPS[sys.argv[2]]:
            try:
                res = call(me, cmd)
                ctx.append_tool_result(res)
                results[name] = {"ok": True, "text": ctx.read(res["handle"])}
            except tianshu.TianshuError as e:
                results[name] = {"ok": False, "status": e.status, "error": e.message}
    except Exception:  # noqa: BLE001 — 验收要把异常原样记下来
        results["error"] = traceback.format_exc()
    results["spawn_race_retries"] = call.retries
    out.write_text(json.dumps(results, ensure_ascii=False, indent=1), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
