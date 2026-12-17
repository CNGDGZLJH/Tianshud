"""E2：把 vLLM 访问日志里的出错请求对到各次运行、各档。

正式 E2 里 vLLM 只回过一种错：400「超过 32768 token 的上下文窗口」。日志里只有时刻，没有是谁发的，
所以按时刻落进哪次运行的时间窗（结束时刻 = 运行日志的修改时刻，开始 = 结束 - wall_s - 2 秒）来对。
各档是按顺序整块跑的，按档的计数是准的；落到具体哪次运行，边界上可能差一两个。

用法：python3 bench/e2_backend_errors.py <mtime.txt> <vllm-400.txt> <runs.csv> [起始时刻]
  mtime.txt：每行「ISO 时刻 运行日志文件名」（oe 上 date -u -r）
  vllm-400.txt：每行「MM-DD HH:MM:SS」（vllm.log 里 ValueError: ... maximum context length 那几行的时刻）
"""

import collections
import csv
import datetime as dt
import sys


def main() -> int:
    mtime, v400, runs_csv = sys.argv[1:4]
    since = dt.datetime.fromisoformat(sys.argv[4]) if len(sys.argv) > 4 else dt.datetime.min
    wall = {
        f"{r['config']}-{r['task']}-s{r['seed']}-r{r['run']}": float(r["wall_s"])
        for r in csv.DictReader(open(runs_csv, encoding="utf-8"))
    }
    runs = []
    for line in open(mtime, encoding="utf-8"):
        t, name = line.split()
        end, name = dt.datetime.fromisoformat(t[:26]), name[:-4]
        runs.append((end - dt.timedelta(seconds=wall[name] + 2), end, name))
    per = collections.Counter()
    for line in open(v400, encoding="utf-8"):
        ts = dt.datetime.strptime(f"{runs[0][1].year}-{line.strip()}", "%Y-%m-%d %H:%M:%S")
        if ts < since:
            continue
        hit = [n for s, e, n in runs if s <= ts <= e]
        per[hit[0] if hit else "未对上"] += 1
    w = csv.writer(sys.stdout)
    w.writerow(["config", "task", "seed", "vllm_400_context_overflow"])
    for name, n in sorted(per.items()):
        parts = name.split("-")
        w.writerow([parts[0], "-".join(parts[1:-2]), parts[-2][1:], n] if len(parts) > 3 else [name, "", "", n])
    return 0


if __name__ == "__main__":
    sys.exit(main())
