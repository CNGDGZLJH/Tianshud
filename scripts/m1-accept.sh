#!/usr/bin/env bash
# 场景一在真 tianshud 上的验收（M1 受限执行器 + 模拟服务）。
# 用法（openEuler，root，仓库根目录，先 make build）：
#   scripts/m1-accept.sh          原来的 5 个任务，任何一个失败就退出
#   scripts/m1-accept.sh --all    scenarios/swe/tasks 下全部任务（附录 B.2「场景一 20 个以上任务」），
#                                 失败的记下来接着跑，最后汇总，有失败时退出码非零
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $EUID == 0 ]] || { echo '请以 root 运行以便创建 cgroup' >&2; exit 1; }
if pgrep -x tianshud >/dev/null; then echo '已有 tianshud 占用验收 cgroup' >&2; exit 1; fi
umask 077
out=$(mktemp -d /var/tmp/tianshu-m1.XXXXXXXX)
export TIANSHU_SOCK="$out/daemon.sock"
mkdir "$out/work" "$out/data"
echo "验收记录保存在 $out"
port=$(.venv/bin/python -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
sed -e "s|^m1_workroot:.*|m1_workroot: $out/work|" -e "s|^data_dir:.*|data_dir: $out/data|" -e "s|127.0.0.1:8900|127.0.0.1:$port|" configs/m1.yaml > "$out/config.yaml"
.venv/bin/python tools/mock_llm.py --port "$port" --no-delay --script tools/scripts/swe_planner.json --script tools/scripts/swe_coder.json --script tools/scripts/swe_tester.json --script tools/scripts/swe_reviewer.json > "$out/mock.log" 2>&1 &
mock=$!
TIANSHU_M1_TRACE=1 ./bin/tianshud -config "$out/config.yaml" > "$out/daemon.log" 2>&1 &
daemon=$!
trap 'kill "$daemon" "$mock" 2>/dev/null || true; wait || true' EXIT
trap 'tail -n 35 "$out/daemon.log" >&2; tail -n 10 "$out/mock.log" >&2' ERR
for ((i=0;i<100;i++)); do
  kill -0 "$daemon" "$mock"; if ./bin/tsctl ps >/dev/null 2>&1; then break; fi; sleep 0.1
done
./bin/tsctl ps >/dev/null
tasks="humanize-001 humanize-002 humanize-003 toolz-001 toolz-002"
all=0
if [[ ${1:-} == --all ]]; then
  all=1
  tasks=$(ls scenarios/swe/tasks | grep -v '^example-')
fi
passed=0 failed=()
for task in $tasks; do
 if ! .venv/bin/python scenarios/swe/run.py --task "$task" --workroot "$out/work" --header --keep > "$out/$task.csv"; then
  [[ $all == 1 ]] || exit 1
  echo "$task FAILED: run.py 出错"; failed+=("$task"); continue
 fi
 ./bin/tsctl tasks > "$out/$task.tasks"
 ./bin/tsctl ps > "$out/$task.agents"
 if .venv/bin/python - "$out" "$task" <<'PY'
import csv, pathlib, sys
out,task=pathlib.Path(sys.argv[1]),sys.argv[2]
with (out/f'{task}.csv').open() as f: row,=csv.DictReader(f)
states=[line.split()[2] for line in (out/f'{task}.tasks').read_text().splitlines() if line.startswith(f'swe-{task}-')]
if row['success']!='1' or row['n_agents']!='4' or states!=['DONE']:
    sys.exit(f"{task} FAILED: success={row['success']} agents={row['n_agents']} states={states}")
print(task,'PASS')
PY
 then passed=$((passed+1))
 else
  [[ $all == 1 ]] || exit 1
  failed+=("$task")
 fi
done
if [[ $all == 0 ]]; then echo "五项通过，记录目录 $out"; exit 0; fi
echo "场景一全部任务：通过 $passed 个，失败 ${#failed[@]} 个${failed[*]:+（${failed[*]}）}，记录目录 $out"
[[ ${#failed[@]} == 0 ]]
