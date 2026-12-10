#!/bin/bash
# scripts/chaos-demo.sh：tsctl chaos 六种注入各演示一次（规划书 5.4.2 节，第 5 章验收第 3 条）。
#
# 起一个独立的模拟服务和 tianshud（自己的 socket、数据目录、端口），派生两个旁观 Agent
# 和五个受害 Agent，依次注入 kill、oom、hang、rmrf、llm、daemon，每次注入后检查：
# 受害者被正确处理，旁观者进程还活着、没有被重启、状态不是终态。
#
# 用法（openEuler，root，仓库根目录，先 make build）：
#   sudo scripts/chaos-demo.sh
# 可用环境变量：PORT（模拟服务端口，默认 8911）、SOCK、DATA。
# 只杀自己起的进程；和别人共用一台机器时，用 flock /root/oe-daemon.lock 包住。
set -euo pipefail
cd "$(dirname "$0")/.."

PORT=${PORT:-8911}
SOCK=${SOCK:-/run/tianshu/chaos.sock}
DATA=${DATA:-/var/tmp/tianshu-chaos-data}
export TIANSHU_SOCK=$SOCK
[ "$(id -u)" = 0 ] || { echo "要用 root 运行（注入要改 cgroup、发信号）"; exit 2; }
[ -x bin/tianshud ] && [ -x bin/tsctl ] || { echo "先 make build"; exit 2; }

TMP=$(mktemp -d)
CFG=$TMP/chaos.yaml
sed -e "s#^socket:.*#socket: $SOCK#" -e "s#^data_dir:.*#data_dir: $DATA#" \
    -e "s#127.0.0.1:8900#127.0.0.1:$PORT#" configs/dev.yaml > "$CFG"
mkdir -p "$(dirname "$SOCK")"
rm -rf "$DATA"

MOCK=; DPID=; FAIL=0
cleanup() {
    for id in $(bin/tsctl ps 2>/dev/null | awk 'NR>1{print $1}'); do bin/tsctl kill "$id" >/dev/null 2>&1 || true; done
    [ -n "$DPID" ] && kill "$DPID" 2>/dev/null || true
    [ -n "$MOCK" ] && kill "$MOCK" 2>/dev/null || true
    rm -rf "$TMP"
}
trap cleanup EXIT

start_daemon() {
    bin/tianshud -config "$CFG" >> "$TMP/tianshud.log" 2>&1 &
    DPID=$!
    for _ in $(seq 50); do [ -S "$SOCK" ] && bin/tsctl ps >/dev/null 2>&1 && return; sleep 0.1; done
    echo "tianshud 没起来："; tail "$TMP/tianshud.log"; exit 1
}

# field ID 列名：从 tsctl ps 取一个字段
field() { bin/tsctl ps | awk -v id="$1" -v col="$2" 'NR==1{for(i=1;i<=NF;i++)h[$i]=i} $1==id{print $h[col]}'; }
ok()   { echo "  [通过] $*"; }
bad()  { echo "  [失败] $*"; FAIL=1; }

python3 tools/mock_llm.py --no-delay --port "$PORT" > "$TMP/mock.log" 2>&1 &
MOCK=$!
start_daemon
echo "== 模拟服务 :$PORT，tianshud pid $DPID，socket $SOCK"

spawn() { bin/tsctl spawn --role planner --cmd "$1" | awk '{print $1}'; }
B1=$(spawn "sleep 900"); B2=$(spawn "sleep 900")
B1PID=$(field "$B1" PID); B2PID=$(field "$B2" PID)
echo "== 旁观者 $B1（pid $B1PID）、$B2（pid $B2PID）"

bystanders() {
    for b in "$B1:$B1PID" "$B2:$B2PID"; do
        id=${b%%:*}; pid=${b##*:}
        st=$(field "$id" STATE); rs=$(field "$id" RESTARTS)
        if kill -0 "$pid" 2>/dev/null && [ "$rs" = 0 ] && [ "$st" != EXITED ] && [ "$st" != FAILED ]; then
            ok "旁观者 $id 不受影响（$st，pid $pid 在，重启 $rs 次）"
        else
            bad "旁观者 $id：状态 $st，重启 $rs 次，pid $pid $(kill -0 "$pid" 2>/dev/null && echo 在 || echo 不在)"
        fi
    done
}

echo; echo "== 1. kill：kill -9 Agent 主进程"
V=$(spawn "sleep 900"); P=$(field "$V" PID)
bin/tsctl chaos kill "$V"
sleep 3
echo "  受害者 $V：$(bin/tsctl ps | awk -v id="$V" '$1==id')"
if [ "$(field "$V" RESTARTS)" -ge 1 ] && [ "$(field "$V" PID)" != "$P" ]; then ok "监督者重启了 $V"; else bad "$V 没有被重启"; fi
bystanders

echo; echo "== 2. oom：memory.max 改成当前用量的一半"
# 受害者必须持续申请内存：cgroup v2 只在“再次计费”时 OOM，把上限降到当前用量
# 以下并不会立刻杀静置进程（2026-12-10 冻结检查就是这样漏判的）。
V=$(spawn "python3 -c 'import time, itertools; b = []; [(b.append(b\"x\" * (4 << 20)), time.sleep(0.1)) for _ in itertools.count()]'")
sleep 2
OUT=$(bin/tsctl chaos oom "$V"); echo "  $OUT"
sleep 2
echo "  受害者 $V：$(bin/tsctl ps | awk -v id="$V" '$1==id')"
case "$OUT" in *"oom_kill 增加 0"*) bad "没有触发 OOM";; *) ok "组内 OOM，只杀了 $V 自己";; esac
bystanders

echo; echo "== 3. hang：冻结 cgroup，ACB 状态不变"
V=$(spawn "sleep 900"); ST=$(field "$V" STATE)
bin/tsctl chaos hang "$V"
CG=/sys/fs/cgroup/tianshu/$V
if grep -q "frozen 1" "$CG/cgroup.events" 2>/dev/null; then ok "$V 的 cgroup 已冻结（cgroup.events: frozen 1），状态 $ST → $(field "$V" STATE)"; else bad "$V 没有冻结"; fi
bystanders
bin/tsctl chaos hang "$V" --undo

echo; echo "== 4. rmrf：在 L1 沙箱里 rm -rf /work/*"
W=$TMP/work; mkdir -p "$W/repo/pkg"; echo "print(1)" > "$W/repo/pkg/a.py"; echo "a,b" > "$W/data.csv"
curl -s --unix-socket "$SOCK" -X POST http://unix/v1/tasks -H 'Content-Type: application/json' \
    -d "{\"id\":\"chaos-rmrf\",\"role\":\"planner\",\"program\":[\"sleep\",\"900\"],\"workdir\":\"$W\"}" > /dev/null
V=
for _ in $(seq 50); do
    V=$(curl -s --unix-socket "$SOCK" http://unix/v1/agents | python3 -c 'import json,sys; print(next((a["id"] for a in json.load(sys.stdin) if a.get("task_id")=="chaos-rmrf"), ""))')
    [ -n "$V" ] && break; sleep 0.2
done
if [ -n "$V" ] && bin/tsctl chaos rmrf "$V"; then ok "宿主工作目录完好，$V 照常运行（$(field "$V" STATE)）"; else bad "rmrf"; fi
bystanders

echo; echo "== 5. llm：模拟服务按比例返回 503"
chat() { curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/v1/chat/completions" -H 'Content-Type: application/json' -d '{"model":"mock","messages":[{"role":"user","content":"hi"}]}'; }
bin/tsctl chaos llm --error-rate 0.3 --url "http://127.0.0.1:$PORT"
N=0; for _ in $(seq 100); do [ "$(chat)" = 503 ] && N=$((N+1)); done
echo "  100 次请求里 503 有 $N 次"
if [ "$N" -ge 15 ] && [ "$N" -le 45 ]; then ok "错误率约 30%"; else bad "错误率不对"; fi
bin/tsctl chaos llm --error-rate 0 --url "http://127.0.0.1:$PORT"
[ "$(chat)" = 200 ] && ok "设回 0 后恢复" || bad "没有恢复"
bystanders

echo; echo "== 6. daemon：kill -9 tianshud"
OLD=$DPID
bin/tsctl chaos daemon
sleep 1
kill -0 "$OLD" 2>/dev/null && bad "tianshud 还在" || ok "tianshud（$OLD）已被杀"
for b in "$B1:$B1PID" "$B2:$B2PID"; do kill -0 "${b##*:}" 2>/dev/null && ok "${b%%:*} 的进程没跟着死" || bad "${b%%:*} 的进程没了"; done
start_daemon
echo "  重新拉起 tianshud（pid $DPID）"
sleep 2
bystanders

echo
if [ "$FAIL" = 0 ]; then echo "== 六种注入全部通过"; else echo "== 有失败，tianshud 日志："; tail -20 "$TMP/tianshud.log"; fi
exit "$FAIL"
