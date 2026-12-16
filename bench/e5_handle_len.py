"""bench/e5_handle_len.py：E5 场景一倍数的对照——句柄 ID 的长度（docs/notes/2026-12-16-E5正式.md）。

12.03 场景一的 E5 数据（B0 / 天枢 5.8–8.0 倍）是在假 tianshud（scenarios/swe/tests/fake_tianshud.py）上测的，
那里的段 ID 是 "seg:" 加 12 位十六进制，共 16 字节；真 tianshud 的段 ID 是 64 位十六进制的 SHA-256
（internal/ctxmgr 的 SegmentID）。天枢一档的传输量是「正文 + 句柄 ID」，句柄 ID 的长度直接进分母。
这里在同一个假 tianshud 上，把段 ID 分别做成 16 字节（原样）和 64 字节（和真 tianshud 一样长），
各跑一遍 E5 的 5 个场景一任务，输出 CSV：handle,task,success,msg_bytes,msg_tokens。
64 字节一档应和真 tianshud 上 share 档的 msg_bytes 逐任务相同。

用法（仓库根目录，不要 root，不起真 tianshud）：.venv/bin/python bench/e5_handle_len.py > E5-handle-len.csv
负责人：安南。
"""

from __future__ import annotations

import csv
import hashlib
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "scenarios/swe/tests"), str(ROOT / "scenarios/swe"), str(ROOT / "tools")]

import fake_tianshud  # noqa: E402
import mock_llm  # noqa: E402
import test_run  # noqa: E402

TASKS = ["humanize-001", "humanize-002", "toolz-001", "toolz-002", "inflection-001"]
STATE = next(c for c in vars(fake_tianshud).values() if isinstance(c, type) and hasattr(c, "new_segment"))
SHORT = STATE.new_segment


def long_segment(self, owner: str, role: str, content: str) -> str:
    """和 SHORT 一样的内容，ID 换成完整的 64 位十六进制（真 tianshud 的长度）。"""
    sid = hashlib.sha256(f"{owner}\0{role}\0{content}\0{self.next('')}".encode()).hexdigest()
    self.segments[sid] = {"id": sid, "role": role, "content": content, "owner": owner}
    return sid


def main(out=sys.stdout) -> int:
    w = csv.writer(out)
    w.writerow(["handle", "task", "success", "msg_bytes", "msg_tokens"])
    for label, fn in (("id16", SHORT), ("id64", long_segment)):
        STATE.new_segment = fn
        try:
            for tid in TASKS:
                _, rules = mock_llm.load_scripts(test_run.SCRIPTS)
                sock, _st, _d, stop = test_run.start(rules)
                try:
                    row = test_run.run_task(sock, tid, Path(tempfile.mkdtemp()) / "w")
                finally:
                    stop()
                w.writerow([label, tid, row["success"], row["msg_bytes"], row["msg_tokens"]])
        finally:
            STATE.new_segment = SHORT
    return 0


if __name__ == "__main__":
    sys.exit(main())
