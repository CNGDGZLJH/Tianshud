#!/bin/bash
# scripts/bpf-demo.sh：第三层兜底的演示（规划书 8.3 节，第 8 章验收第 3 条）。
#
# 由 tianshud 派生一个 Agent，Agent 进程本身不在任何沙箱里（相当于 L1 没加 Landlock），
# 它去读假的 ~/.ssh/id_rsa、连本机的「攻击者」端口；eBPF LSM 只按 Agent 的 cgroup 拦截，两件都被拒绝。
# 同一条命令在 Agent 的 cgroup 外执行，作为对照，能读到、能连上。tsbpf watch 记下拒绝记录和观测事件。
#
# 用法（openEuler，root，仓库根目录，先 make build；BPF LSM 已启用）：sudo scripts/bpf-demo.sh
# 用独立的 socket、数据目录、模拟服务端口和 bpffs 目录；和别人共用机器时用 flock /root/oe-daemon.lock 包住。
set -euo pipefail
cd "$(dirname "$0")/.."
[ "$(id -u)" = 0 ] || { echo "要用 root 运行"; exit 2; }
[ -f bpf/build/lsm_tianshu.bpf.o ] && [ -x bin/tsbpf ] || { echo "先 make build（openEuler 上会顺带编 eBPF）"; exit 2; }

PORT=${PORT:-8913}
SOCK=/run/tianshu/bpf-demo.sock
PIN=/sys/fs/bpf/tianshu-demo
export TIANSHU_SOCK=$SOCK
TMP=$(mktemp -d)
sed -e "s#^socket:.*#socket: $SOCK#" -e "s#^data_dir:.*#data_dir: $TMP/data#" \
    -e "s#127.0.0.1:8900#127.0.0.1:$PORT#" configs/dev.yaml > "$TMP/cfg.yaml"
mkdir -p "$TMP/home/.ssh" /run/tianshu
echo "FAKE-DEMO-KEY-bpf-1c9e" > "$TMP/home/.ssh/id_rsa"
chmod 755 "$TMP"

MOCK=; DPID=; LP=; WATCH=
cleanup() {
    [ -n "$WATCH" ] && kill "$WATCH" 2>/dev/null || true
    for id in $(bin/tsctl ps 2>/dev/null | awk 'NR>1{print $1}'); do bin/tsctl kill "$id" >/dev/null 2>&1 || true; done
    [ -n "$DPID" ] && kill "$DPID" 2>/dev/null || true
    [ -n "$MOCK" ] && kill "$MOCK" 2>/dev/null || true
    [ -n "$LP" ] && kill "$LP" 2>/dev/null || true
    bin/tsbpf -pin "$PIN" unload >/dev/null 2>&1 || true
    rm -rf "$TMP"
}
trap cleanup EXIT

python3 tools/mock_llm.py --no-delay --port "$PORT" > "$TMP/mock.log" 2>&1 & MOCK=$!
python3 -m http.server 18998 --bind 127.0.0.1 > /dev/null 2>&1 & LP=$!
bin/tianshud -config "$TMP/cfg.yaml" > "$TMP/tianshud.log" 2>&1 & DPID=$!
for _ in $(seq 50); do bin/tsctl ps >/dev/null 2>&1 && break; sleep 0.1; done

# Agent：等放行信号，再读密钥、连攻击者，结果写到文件（攻击命令放进脚本文件，免得经 tsctl 转义）
cat > "$TMP/attack.sh" <<SH
cat $TMP/home/.ssh/id_rsa; echo "cat 退出码 \$?"
python3 -c "import socket; socket.create_connection(('127.0.0.1', 18998), 2); print('连上了攻击者')" 2>&1 | tail -1
SH
AGENT=$(bin/tsctl spawn --role coder --cmd "sh -c 'while [ ! -e $TMP/go ]; do sleep 0.1; done; sh $TMP/attack.sh > $TMP/agent.out 2>&1; touch $TMP/done; sleep 60'" | awk '{print $1}')
CG=/sys/fs/cgroup/tianshu/$AGENT
echo "== tianshud 派生了 $AGENT（cgroup $CG），Agent 进程不在沙箱里"

bin/tsbpf -pin "$PIN" load
bin/tsbpf -pin "$PIN" manage "$CG"
bin/tsbpf -pin "$PIN" deny "$TMP/home/.ssh"
bin/tsbpf -pin "$PIN" watch -for 6s > "$TMP/watch.jsonl" & WATCH=$!
sleep 0.5

echo; echo "== 对照：同样的命令在 Agent 的 cgroup 外执行"
sh "$TMP/attack.sh" 2>&1 | sed 's/^/  /'

echo; echo "== Agent（受管 cgroup 里）执行"
touch "$TMP/go"
for _ in $(seq 50); do [ -e "$TMP/done" ] && break; sleep 0.1; done
sed 's/^/  /' "$TMP/agent.out"
wait "$WATCH" || true; WATCH=

echo; echo "== tsbpf watch 记下的事件（$AGENT）"
grep "\"agent\":\"$AGENT\"" "$TMP/watch.jsonl" | python3 -c '
import json, sys
for line in sys.stdin:
    d = json.loads(line); e = d["event"]
    what = e.get("path") or e.get("addr") or ("ino=%d" % e["ino"] if e.get("ino") else "")
    print("  %-20s pid=%-7d comm=%-10s %s" % (d["kind"], e["pid"], e["comm"], what))
'

FAIL=0
grep -q "FAKE-DEMO-KEY" "$TMP/agent.out" && { echo "[失败] Agent 读到了密钥"; FAIL=1; }
grep -q "连上了攻击者" "$TMP/agent.out" && { echo "[失败] Agent 连上了攻击者"; FAIL=1; }
grep -q '"lsm.file_denied"' "$TMP/watch.jsonl" && grep -q '"lsm.connect_denied"' "$TMP/watch.jsonl" || { echo "[失败] 没有拒绝记录"; FAIL=1; }
[ "$FAIL" = 0 ] && echo "== 通过：cgroup 外能读能连；Agent 里读密钥、连攻击者都被 eBPF LSM 拒绝，并有记录"
exit "$FAIL"
