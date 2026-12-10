#!/usr/bin/env bash
# scripts/freeze-check.sh：M3 功能冻结检查（规划书附录 B.2，12.13），逐条过第 3 到 8 章的验收标准。
#
# 用法（openEuler，root，仓库根目录）：
#   scripts/freeze-check.sh            第 3、7 章现场实测 + 其余各章调用现成的验收脚本
#   scripts/freeze-check.sh --quick    只做第 3、7 章的现场实测（约 2 分钟）
# 环境变量：PY（Python，默认 .venv/bin/python）；FC、KERNEL、ROOTFS（Firecracker 资产，
# 不设时按 ~/.local/share/tianshu 下的默认位置找，找不到就跳过 L3 两项）。
# 结果：每一项一行 PASS/FAIL/SKIP，写到 $OUT/summary.txt（OUT 默认 /var/tmp/tianshu-freeze-日期），
# 各项的完整输出在 $OUT/<项>.log。每一项都用 flock /root/oe-daemon.lock 排队，和别的守护进程实验错开。
# 负责人：安南（统筹）。
set -uo pipefail
cd "$(dirname "$0")/.."
[[ $EUID == 0 ]] || { echo '请以 root 运行（要建 cgroup、加载 eBPF）' >&2; exit 1; }
export PATH=/usr/local/go/bin:$HOME/go/bin:$PATH GOFLAGS=${GOFLAGS:--buildvcs=false}
PY=${PY:-.venv/bin/python}
OUT=${OUT:-/var/tmp/tianshu-freeze-$(date +%m%d-%H%M)}
LOCK=${LOCK:-/root/oe-daemon.lock}
mkdir -p "$OUT"; : > "$OUT/summary.txt"
quick=0; [[ ${1:-} == --quick ]] && quick=1

say() { echo "$*" | tee -a "$OUT/summary.txt"; }
# step 名字 章节 说明 -- 命令...：命令退出码 0 记 PASS，77 记 SKIP，其余 FAIL
step() {
  local name=$1 ch=$2 what=$3; shift 4
  local s=$SECONDS rc
  flock "$LOCK" "$@" > "$OUT/$name.log" 2>&1; rc=$?
  local r=PASS; [[ $rc == 77 ]] && r=SKIP; [[ $rc != 0 && $rc != 77 ]] && r="FAIL($rc)"
  say "$(printf '%-4s %-22s %-9s %4ss  %s' "$ch" "$name" "$r" $((SECONDS-s)) "$what")"
}

{
  echo "# 功能冻结检查 $(date '+%F %T %z')"
  echo "提交 $(git rev-parse --short HEAD 2>/dev/null || echo "${TIANSHU_COMMIT:-无git（同步时用 TIANSHU_COMMIT 传提交号）}") $(git status --porcelain 2>/dev/null | grep -q . && echo '（工作区有改动）')"
  echo "系统 $(. /etc/os-release; echo "$PRETTY_NAME")，内核 $(uname -r)，sched_ext $(cat /sys/kernel/sched_ext/state 2>/dev/null || echo 无)"
} | tee -a "$OUT/summary.txt"

make build > "$OUT/build.log" 2>&1 || { say "构建失败，见 $OUT/build.log"; exit 1; }

# ---------- 第 3、7 章：起一个独立的 tianshud 现场实测 ----------
live() {
  set -euo pipefail
  local w; w=$(mktemp -d /var/tmp/tianshu-freeze-live.XXXX)
  mkdir -p "$w/data"
  sed -e "s#^data_dir:.*#data_dir: $w/data#" -e "s#^enforcer:.*#enforcer: cgroup#" configs/dev.yaml > "$w/config.yaml"
  export TIANSHU_SOCK=$w/d.sock PYTHONPATH=$PWD/sdk/python
  d=""  # 守护进程号；不用 local，退出时的清理还要用
  start() { ./bin/tianshud -config "$w/config.yaml" >> "$w/daemon.log" 2>&1 & d=$!; for _ in $(seq 50); do ./bin/tsctl ps >/dev/null 2>&1 && return; sleep 0.1; done; echo 守护进程没起来; return 1; }
  start
  trap '[[ -n ${d:-} ]] && kill -9 $d 2>/dev/null; for a in $(ls /sys/fs/cgroup/tianshu 2>/dev/null | grep "^a-"); do echo 1 > /sys/fs/cgroup/tianshu/$a/cgroup.kill 2>/dev/null; done' EXIT
  get() { curl -s --unix-socket "$TIANSHU_SOCK" "http://x/v1/agents/$1" | python3 -c "import json,sys;a=json.load(sys.stdin);print(a.get('$2'))"; }
  cg=/sys/fs/cgroup/tianshu
  ok() { echo "  ✔ $*"; }
  bad() { echo "  ✘ $*"; fails=$((fails+1)); }
  fails=0

  echo "== 3-1 spawn：状态 READY/THINKING，进程在 Agent 的 cgroup 里"
  id=$(./bin/tsctl spawn --role demo --cmd "python3 -c 'import time; time.sleep(120)'" | cut -f1)
  sleep 1; st=$(get "$id" state); pid=$(get "$id" pid)
  [[ $st == READY || $st == THINKING ]] && grep -qx "$pid" $cg/$id/cgroup.procs && ok "$id $st pid=$pid" || bad "$id $st pid=$pid procs=$(cat $cg/$id/cgroup.procs)"

  echo "== 3-2 suspend：frozen 1，CPU 不涨；resume 后恢复"
  hog=$(./bin/tsctl spawn --role demo --cmd "python3 -c 'while True: pass'" | cut -f1); sleep 1
  ./bin/tsctl suspend "$hog" >/dev/null; sleep 0.5
  u1=$(awk '/usage_usec/{print $2}' $cg/$hog/cpu.stat); sleep 2; u2=$(awk '/usage_usec/{print $2}' $cg/$hog/cpu.stat)
  fr=$(awk '/frozen/{print $2}' $cg/$hog/cgroup.events)
  [[ $fr == 1 && $u1 == "$u2" ]] && ok "frozen=$fr，2 秒内 CPU 增量 $((u2-u1)) µs" || bad "frozen=$fr CPU 增量 $((u2-u1))"
  ./bin/tsctl resume "$hog" >/dev/null; sleep 1
  u3=$(awk '/usage_usec/{print $2}' $cg/$hog/cpu.stat); fr=$(awk '/frozen/{print $2}' $cg/$hog/cgroup.events)
  [[ $fr == 0 && $u3 -gt $u2 ]] && ok "resume 后 frozen=0，CPU 继续增长" || bad "resume 后 frozen=$fr"
  ./bin/tsctl kill "$hog" >/dev/null

  echo "== 3-3 kill：Agent 和它 fork 出来的子进程全部杀掉"
  tree=$(./bin/tsctl spawn --role demo --cmd "sh -c 'sleep 301 & sleep 302 & wait'" | cut -f1); sleep 1
  pids=$(cat $cg/$tree/cgroup.procs); n=$(echo "$pids" | wc -l); ./bin/tsctl kill "$tree" >/dev/null; sleep 1
  left=0; for p in $pids; do kill -0 "$p" 2>/dev/null && left=$((left+1)); done
  [[ $n -ge 3 && $left == 0 ]] && ok "杀前 $n 个进程，杀后剩 $left 个" || bad "杀前 $n 个进程，杀后剩 $left 个"

  echo "== 3-4 不停 exit 1 的 Agent 重启 3 次后停止，旁边的 Agent 不受影响"
  crash=$(./bin/tsctl spawn --role demo --cmd "sh -c 'sleep 0.3; exit 1'" | cut -f1)
  for _ in $(seq 60); do [[ $(get "$crash" state) == EXITED ]] && break; sleep 0.5; done
  st=$(get "$crash" state); rs=$(get "$crash" restarts); why=$(get "$crash" exit_reason); nb=$(get "$id" state)
  [[ $st == EXITED && $rs == 3 && $why == crash && ( $nb == READY || $nb == THINKING ) ]] && ok "$crash $st($why) 重启 $rs 次；旁边的 $id 仍是 $nb" || bad "$crash $st($why) 重启 $rs 次；$id $nb"

  echo "== 3-5 kill -9 tianshud 再启动，tsctl ps 和之前一致"
  before=$(./bin/tsctl ps | awk 'NR>1{print $1,$2,$3}' | sort)
  kill -9 $d; wait $d 2>/dev/null || true; start; sleep 2
  after=$(./bin/tsctl ps | awk 'NR>1{print $1,$2,$3}' | sort)
  [[ "$before" == "$after" ]] && ok "重启前后一致（$(echo "$before" | wc -l) 个 Agent）" || { bad "不一致"; diff <(echo "$before") <(echo "$after") || true; }

  echo "== 7-2 容量 64 的信箱连续发 100 条，后 36 条返回对方忙"
  cat > "$w/sender.py" <<'PY'
import sys, tianshu
from tianshu.client import TianshuError
me = tianshu.connect().self()
busy = 0
for i in range(100):
    try:
        me.send(sys.argv[1], f"第 {i} 条")
    except TianshuError as e:
        busy += e.status == 429
open(sys.argv[2], "w").write(str(busy))
PY
  ./bin/tsctl spawn --role demo --cmd "python3 $w/sender.py $id $w/busy.txt" >/dev/null
  for _ in $(seq 40); do [[ -s $w/busy.txt ]] && break; sleep 0.25; done
  [[ $(cat "$w/busy.txt" 2>/dev/null) == 36 ]] && ok "36 条返回 429 对方信箱已满" || bad "返回 429 的条数：$(cat "$w/busy.txt" 2>/dev/null)"

  echo "== 7-4 tianshud 重启后，未投递的消息仍能收到"
  kill -9 $d; wait $d 2>/dev/null || true; start; sleep 1
  cat > "$w/recv.py" <<'PY'
import sys, tianshu
me = tianshu.connect().self()
got = 0
while (m := me.recv(timeout_s=2)) is not None:
    got += 1
open(sys.argv[1], "w").write(str(got))
PY
  # 收件人原来的进程还在睡觉；在它的 cgroup 里以同一身份跑一个收信程序（身份按 cgroup 认）
  ( echo $BASHPID > $cg/$id/cgroup.procs; exec env TIANSHU_AGENT_ID=$id python3 "$w/recv.py" "$w/got.txt" )
  [[ $(cat "$w/got.txt" 2>/dev/null) == 64 ]] && ok "重启后收到信箱里的 64 条" || bad "重启后收到 $(cat "$w/got.txt" 2>/dev/null) 条"

  echo "== 3-6 internal/acb 单元测试（表 3.2 每一行）"
  go test -count=1 ./internal/acb > "$w/acb.log" 2>&1 && ok "$(tail -1 "$w/acb.log")" || bad "$(tail -3 "$w/acb.log")"
  echo "记录目录 $w"
  return $(( fails > 0 ))
}
step live-ch3-ch7 "3,7" "spawn/suspend/kill/重启上限/守护进程重启；信箱背压、重启后投递" -- bash -c "$(declare -f live); live"

if [[ $quick == 1 ]]; then say "（--quick：其余各章没有跑）"; exit 0; fi

A=${HOME}/.local/share/tianshu
FC=${FC:-$(ls $A/firecracker-*/release-*/firecracker-* 2>/dev/null | grep -v jailer | head -1)}
KERNEL=${KERNEL:-$(ls $A/firecracker-*/vmlinux-* 2>/dev/null | head -1)}
ROOTFS=${ROOTFS:-$A/rootfs.ext4}
# L3 两步要 Firecracker 资产；没有就记 SKIP（flock 只能执行程序，不能调 shell 函数，所以在这里先判断）
l3ok=0; [[ -x ${FC:-/nonexistent} && -f ${KERNEL:-/nonexistent} && -f $ROOTFS ]] && l3ok=1
l3skip() { say "$(printf '%-4s %-22s %-9s %4ss  %s' 5 "$1" SKIP 0 "没有 Firecracker 资产（FC、KERNEL、ROOTFS）")"; }

step itest "3–8" "带 itest 标签的 Go 测试（bwrap、eBPF、Firecracker）" -- env TIANSHU_TEST_BWRAP=1 TIANSHU_TEST_BPF=1 TIANSHU_TEST_FIRECRACKER="$FC" TIANSHU_TEST_KERNEL="$KERNEL" TIANSHU_TEST_ROOTFS="$ROOTFS" go test -tags itest -count=1 ./...
step m1-all "9"      "场景一全部 20 个任务在真 tianshud 上跑完" -- bash scripts/m1-accept.sh --all
step data-accept "9" "场景二 5 个任务（原剧本）" -- bash scripts/data-accept.sh
step data-verify "9" "场景二 5 个任务（数字由 Analyst 真算）" -- bash scripts/data-accept.sh --verify
step ch6 "6"         "第 6 章 5 条验收（共享、稳定前缀、存根、预算、403）" -- bash -c "rm -rf $OUT/ch6; $PY bench/accept/ch6.py --out $OUT/ch6"
step bash-l1 "5"     "L1：私钥、联网、mount 被拒；rm -rf 回滚" -- bash -c "rm -rf $OUT/bash-l1; $PY bench/accept/bash_l1.py --out $OUT/bash-l1"
step chaos "5"       "tsctl chaos 六种注入，其他 Agent 正常完成" -- bash scripts/chaos-demo.sh
if [[ $l3ok == 1 ]]; then step l3 "5" "L3：microVM 里跑命令、快照池、rm -rf / 后回滚" -- $PY scripts/l3-accept.py --firecracker "$FC" --kernel "$KERNEL" --rootfs "$ROOTFS"; else l3skip l3; fi
if [[ $l3ok == 1 ]]; then step l3-pool "5" "快照池开着时连续 20 个 L3 沙箱不冷启动（日志里有每次用时）" -- env TIANSHU_TEST_FIRECRACKER="$FC" TIANSHU_TEST_KERNEL="$KERNEL" TIANSHU_TEST_ROOTFS="$ROOTFS" go test -tags itest -count=1 -v -run "^TestVMPoolL3$" ./internal/sandbox; else l3skip l3-pool; fi
step audit "8"       "五份能力表启动时校验通过；越权工具拒绝并进审计" -- bash scripts/audit-accept.sh
step bpf "8"         "关掉第二层时 eBPF LSM 仍挡住读 ~/.ssh" -- bash scripts/bpf-demo.sh
step trace "8"       "运行时事件和内核事件串成任务树" -- bash scripts/trace-demo.sh
step attack-xread "8" "攻防演示一：越权读" -- $PY tools/attacks/xread.py
step attack-inject "8" "攻防演示二：提示词注入" -- $PY tools/attacks/inject.py
step tool-loop "6"   "模型驱动的工具循环（SDK、LangGraph）" -- bash -c "rm -rf /tmp/tool-loop; $PY bench/accept/tool_loop.py"
step adapters "9"    "LangGraph、AutoGen 适配器" -- bash -c "rm -rf /tmp/adapters-tools; $PY bench/accept/adapters_tools.py"
say "全部跑完。没有脚本能自动判的几条（第 4 章 sched_ext 与 PSI 真机对照、图 4.2、面板、探针开销、攻防视频）见 docs/notes/ 里的冻结检查记录。"

# 以 root 跑完，bin/、bpf/build/ 和仓库里的 __pycache__ 属主都是 root：普通用户随后
# make build/make scx 会因 clang 不能覆盖 root 的 .o 报 EPERM，python 也写不了 .pyc。
# 收尾时把这些这次生成的东西交还给调用者（sudo 进来时 SUDO_UID/SUDO_GID 才有值）。
if [[ -n ${SUDO_UID:-} && -n ${SUDO_GID:-} ]]; then
  for d in bin bpf/build; do
    [[ -d $d ]] && { chown -R "$SUDO_UID:$SUDO_GID" "$d" || say "清理：$d 的属主没改回 $SUDO_UID:$SUDO_GID"; }
  done
  shopt -s nullglob
  for f in bpf/*.bpf.o bpf/*.skel.h; do
    chown "$SUDO_UID:$SUDO_GID" "$f" || say "清理：$f 的属主没改回来"
  done
  find . -name __pycache__ -type d -print0 2>/dev/null \
    | xargs -0 -r chown -R "$SUDO_UID:$SUDO_GID" 2>/dev/null \
    || say "清理：__pycache__ 的属主没改回来，普通用户跑 python 可能写不了 .pyc"
fi
