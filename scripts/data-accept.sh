#!/usr/bin/env bash
# 场景二在真 tianshud 上的验收（issue #7）：M1 受限执行器（configs/m1.yaml）＋模拟服务，跑 5 个任务。
# 用法（openEuler，root，仓库根目录，先 make build）：
#   scripts/data-accept.sh            原剧本
#   scripts/data-accept.sh --verify   验证剧本（scenarios/data/gen_verify.py）：数字必须是 Analyst 真算出来的
# 环境变量 PY 指定 Python（默认 .venv/bin/python）。最后列出审计日志里各角色工具调用的结论。
# 只杀自己起的 tianshud 和模拟服务；和别人共用一台机器时用 flock 包住整段，避免争 cgroup。
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $EUID == 0 ]] || { echo '请以 root 运行以便创建 cgroup' >&2; exit 1; }
py=${PY:-.venv/bin/python}
umask 077
out=$(mktemp -d /var/tmp/tianshu-data.XXXXXXXX)
export TIANSHU_SOCK="$out/daemon.sock"
mkdir "$out/work" "$out/data"
analyst=tools/scripts/data_analyst.json reporter=tools/scripts/data_reporter.json
if [[ ${1:-} == --verify ]]; then
  analyst=$out/verify_analyst.json reporter=$out/verify_reporter.json
  $py scenarios/data/gen_verify.py "$analyst" "$reporter"
fi
echo "记录目录 $out，剧本 $analyst $reporter"
port=$($py -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
sed -e "s|^m1_workroot:.*|m1_workroot: $out/work|" -e "s|^data_dir:.*|data_dir: $out/data|" \
    -e "s|127.0.0.1:8900|127.0.0.1:$port|" configs/m1.yaml > "$out/config.yaml"
$py tools/mock_llm.py --port "$port" --no-delay --script tools/scripts/data_coordinator.json \
    --script "$analyst" --script "$reporter" > "$out/mock.log" 2>&1 &
mock=$!
./bin/tianshud -config "$out/config.yaml" > "$out/daemon.log" 2>&1 &
daemon=$!
trap 'kill "$daemon" "$mock" 2>/dev/null || true; wait "$daemon" "$mock" 2>/dev/null || true' EXIT
for ((i=0;i<100;i++)); do
  kill -0 "$daemon" "$mock"; if ./bin/tsctl ps >/dev/null 2>&1; then break; fi; sleep 0.1
done
./bin/tsctl ps >/dev/null
fail=0
for task in data-001 data-002 data-003 data-004 data-005; do
  $py scenarios/data/run.py --task "$task" --workroot "$out/work" --sock "$TIANSHU_SOCK" --header --keep > "$out/$task.csv" || true
  $py - "$out" "$task" <<'PY' || fail=1
import csv, pathlib, sys
out, task = pathlib.Path(sys.argv[1]), sys.argv[2]
with (out / f"{task}.csv").open() as f:
    row, = csv.DictReader(f)
print(task, "PASS" if row["success"] == "1" else "FAIL", "agents", row["n_agents"], "msg_bytes", row["msg_bytes"])
sys.exit(row["success"] != "1")
PY
done
echo "== 审计日志：事件 角色 工具 结论 次数"
$py - "$out/data/tool-audit.jsonl" <<'PY'
import collections, json, sys
c = collections.Counter()
for line in open(sys.argv[1]):
    e = json.loads(line)
    d = {**e, **(e.get("data") or {})}
    c[(d.get("kind"), d.get("role"), d.get("tool"), d.get("outcome"))] += 1
for k, v in sorted(c.items(), key=str):
    print(*k, v)
PY
exit $fail
