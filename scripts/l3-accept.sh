#!/bin/bash
# scripts/l3-accept.sh：L3 快照池接进 tianshud 后的实机验收（规划书第 5 章验收，王浩的任务，安南代推进）。
#
# tianshud 带 l3 配置启动：起快照池（冷启动一台、打金快照、后台补池）。coder 的能力表里 bash 是 L3，
# 所以 Agent 调 bash 时 tianshud 给它分一台 microVM，命令在 VM 里执行；bash 在 snapshot_before 里，
# 每次执行前打 VM 快照，执行后 /work/repo 一半以上的文件没了就自动回滚。
#   1. 一个 coder Agent：看 VM 内核、宿主文件是否可见；VM 里写小项目跑 pytest；rm -rf /；再跑 pytest。
#   2. 连续派生 20 个 coder Agent，各调一次 bash：从 tianshud 日志数冷启动次数（只应有金快照那 1 次）。
#
# 用法（openEuler，root，有 /dev/kvm，仓库根目录，先 make build、make rootfs）：sudo scripts/l3-accept.sh
# 资产位置用 FC、FC_KERNEL、FC_ROOTFS 覆盖。用独立的 socket、数据目录和模拟服务端口；
# 和别人共用机器时用 flock /root/oe-daemon.lock 包住。
set -euo pipefail
cd "$(dirname "$0")/.."
[ "$(id -u)" = 0 ] || { echo "要用 root 运行"; exit 2; }
[ -x bin/tianshud ] && [ -x bin/tsctl ] || { echo "先 make build"; exit 2; }
[ -c /dev/kvm ] || { echo "没有 /dev/kvm"; exit 2; }
A=/root/.local/share/tianshu
FC=${FC:-$A/firecracker-v1.18.0/release-v1.18.0-x86_64/firecracker-v1.18.0-x86_64}
FC_KERNEL=${FC_KERNEL:-$A/firecracker-v1.18.0/vmlinux-6.1.155}
FC_ROOTFS=${FC_ROOTFS:-$A/rootfs.ext4}
N=${N:-20}
POOL=${POOL:-4}
PORT=${PORT:-8914}
SOCK=/run/tianshu/l3-accept.sock
export TIANSHU_SOCK=$SOCK
# 每个 Agent 第一次调 bash 都打一份完整内存快照（256 MiB），不要放在 tmpfs 的 /tmp 上
TMP=$(mktemp -d -p /var/tmp)
sed -e "s#^socket:.*#socket: $SOCK#" -e "s#^data_dir:.*#data_dir: $TMP/data#" \
    -e "s#127.0.0.1:8900#127.0.0.1:$PORT#" configs/dev.yaml > "$TMP/cfg.yaml"
cat >> "$TMP/cfg.yaml" <<YAML

l3:
  firecracker: $FC
  kernel: $FC_KERNEL
  rootfs: $FC_ROOTFS
  pool_size: $POOL
YAML
mkdir -p /run/tianshu "$TMP/out"

MOCK=; DPID=
cleanup() {
    for id in $(bin/tsctl ps 2>/dev/null | awk 'NR>1{print $1}'); do bin/tsctl kill "$id" >/dev/null 2>&1 || true; done
    [ -n "$DPID" ] && kill "$DPID" 2>/dev/null && wait "$DPID" 2>/dev/null || true
    [ -n "$MOCK" ] && kill "$MOCK" 2>/dev/null || true
    [ -n "${KEEP:-}" ] && { echo "保留了 $TMP"; return; }
    rm -rf "$TMP"
}
trap cleanup EXIT

python3 tools/mock_llm.py --no-delay --port "$PORT" > "$TMP/mock.log" 2>&1 & MOCK=$!
T0=$(date +%s%N)
bin/tianshud -config "$TMP/cfg.yaml" > "$TMP/tianshud.log" 2>&1 & DPID=$!
for _ in $(seq 300); do bin/tsctl ps >/dev/null 2>&1 && break; sleep 0.1; done
echo "== tianshud 就绪用了 $(( ($(date +%s%N) - T0) / 1000000 )) ms"
grep "L3 快照池就绪" "$TMP/tianshud.log" | sed 's/^/  /'
sleep 2 # 等后台补池

wait_out() { for _ in $(seq 600); do [ -s "$1" ] && return 0; sleep 0.1; done; return 1; }
FAIL=0

echo; echo "== 1. coder Agent 的 bash 在 microVM 里执行"
AGENT=$(bin/tsctl spawn --role coder --cmd "python3 $PWD/bench/accept/l3_agent.py $TMP/out/full.json full" | awk '{print $1}')
wait_out "$TMP/out/full.json" || { echo "[失败] $AGENT 没有写出结果"; FAIL=1; }
python3 - "$TMP/out/full.json" <<'PY' || FAIL=1
import json, sys
r = json.load(open(sys.argv[1]))
for k in ("where", "pytest", "rmrf", "after_rmrf"):
    v = r.get(k, {})
    print("-- %s：%s" % (k, "成功" if v.get("ok") else v))
    for line in v.get("text", "").strip().splitlines()[-8:]:
        print("   " + line)
if "error" in r:
    print(r["error"]); sys.exit(1)
w, p, a = r["where"].get("text", ""), r["pytest"].get("text", ""), r["after_rmrf"].get("text", "")
bad = []
if "6.1." not in w: bad.append("bash 不在 guest 内核里执行")
if "id_rsa" in w or "authorized_keys" in w or ".sock" in w: bad.append("VM 里看到了宿主文件")
if "2 passed" not in p: bad.append("VM 里 pytest 没通过")
if "已把 microVM 回滚" not in r["rmrf"].get("text", ""): bad.append("rm -rf / 后没有自动回滚")
if "2 passed" not in a: bad.append("回滚后 pytest 没通过")
for b in bad: print("[失败] " + b)
sys.exit(1 if bad else 0)
PY

echo; echo "== 2. 连续派生 $N 个 coder Agent，各调一次 bash（池 $POOL 台）"
T1=$(date +%s%N)
for i in $(seq "$N"); do
    bin/tsctl spawn --role coder --cmd "python3 $PWD/bench/accept/l3_agent.py $TMP/out/one-$i.json one" > /dev/null
done
for i in $(seq "$N"); do wait_out "$TMP/out/one-$i.json" || { echo "[失败] 第 $i 个没有写出结果"; FAIL=1; }; done
echo "  $N 个 Agent 全部拿到 bash 结果用了 $(( ($(date +%s%N) - T1) / 1000000 )) ms"
OK=$(grep -l '"ok": true' "$TMP"/out/one-*.json 2>/dev/null | wc -l)
echo "  bash 成功：$OK / $N（派生竞争导致的 403 重试：$(cat "$TMP"/out/*.json | grep -o '"spawn_race_retries": [1-9][0-9]*' | wc -l) 个 Agent）"
[ "$OK" = "$N" ] || { echo "[失败] 有 $((N - OK)) 个 Agent 的 bash 没有成功"; grep -h "L3 执行" "$TMP/tianshud.log" | head -3 || true; FAIL=1; }
python3 - "$TMP/tianshud.log" "$N" <<'PY' || FAIL=1
import re, sys
lines = [l for l in open(sys.argv[1], encoding="utf-8") if "分配 microVM" in l]
def f(l, k):
    m = re.search(r"\b%s=(\S+)" % k, l)
    return m.group(1) if m else ""
lines = lines[-int(sys.argv[2]):]
took = sorted(f(l, "took") for l in lines)
last = lines[-1]
print("  分配记录 %d 条；最后一条：冷启动 %s 次（含金快照那 1 次），快照恢复 %s 次，池命中 %s 次，池空现场恢复 %s 次"
      % (len(lines), f(last, "cold_boots"), f(last, "restores"), f(last, "hits"), f(last, "misses")))
print("  每次分配（含建 /work/repo）用时：" + " ".join(f(l, "took") for l in lines))
if f(last, "cold_boots") != "1" or any(f(l, "restored") != "true" for l in lines):
    print("[失败] 连续申请时出现了现场冷启动"); sys.exit(1)
PY
sleep 6
grep "回收 microVM" "$TMP/tianshud.log" | tail -2 | sed 's/^/  /'
echo "  firecracker 进程：$(pgrep -fc -- "--api-sock $TMP/data/l3" || true) 台（池里常备 $POOL 台，加上还没回收的）"

[ "$FAIL" = 0 ] && echo "== 通过：bash 在 microVM 里执行、pytest 通过；rm -rf / 后自动回滚、pytest 照常；连续 $N 个 L3 沙箱没有现场冷启动"
exit "$FAIL"
