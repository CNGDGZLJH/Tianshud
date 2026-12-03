"""用一次性子进程验证 kill 和 cgroup OOM。用法：python3 tools/chaos.py kill|oom。"""

import argparse
import json
import signal
import subprocess
import sys
import tempfile
from pathlib import Path


def inject(mode: str) -> dict[str, int]:
    if mode not in ("kill", "oom"):
        raise ValueError("需要 kill 或 oom")
    group = Path(tempfile.mkdtemp(prefix="tianshu-chaos-", dir="/sys/fs/cgroup"))
    try:
        # 在允许子进程分配内存之前，先完成限额配置和迁移。
        (group / "memory.max").write_text(str(32 << 20))
        (group / "memory.swap.max").write_text("0")
        events = group / "memory.events.local"

        def oom_kills() -> int:
            return int(dict(line.split() for line in events.read_text().splitlines())["oom_kill"])

        before = oom_kills()
        child = "import sys; sys.stdin.buffer.read(1); data = bytearray(48 << 20)"
        with subprocess.Popen([sys.executable, "-I", "-S", "-c", child], stdin=subprocess.PIPE) as proc:
            try:
                (group / "cgroup.procs").write_text(str(proc.pid))
                if mode == "kill":
                    proc.kill()
                else:
                    proc.stdin.write(b"1")
                    proc.stdin.flush()
                status = proc.wait(timeout=10)
            finally:
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()
        delta = oom_kills() - before
        if status != -signal.SIGKILL or delta != int(mode == "oom"):
            raise RuntimeError(f"{mode} 未得到预期证据，退出状态 {status}，OOM 计数增量 {delta}")
        return {"returncode": status, "oom_kill_delta": delta}
    finally:
        group.rmdir()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("kill", "oom"))
    print(json.dumps(inject(parser.parse_args().mode)))
