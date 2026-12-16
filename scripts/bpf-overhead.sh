#!/bin/bash
# scripts/bpf-overhead.sh：开关 eBPF 程序的开销（规划书 8.7 节、第 8 章验收第 6 条、实验 E7 的一部分）。
#
# 在一个临时 cgroup 里跑两种负载，各重复 REPS 次取中位数：
#   exec：fork+exec /bin/true N_EXEC 次（触发 exec、exit 探针）
#   open：Python 里以写方式打开同一个文件 N_OPEN 次（触发 openat 探针和 file_open LSM）
# 三档：不加载；加载但这个 cgroup 不受管（其他进程只付一次查表）；加载且受管（每次都写事件）。
# 受管时 ring buffer 由 tsbpf watch 持续读走，和正式运行一样。
#
# 用法（openEuler，root，仓库根目录，先 make build）：sudo scripts/bpf-overhead.sh > overhead.csv
# 给了 RAW=文件 时，把每一次重复的结果追加写进那个 CSV（round,mode,workload,i,us_per_op），
# 轮次编号取 ROUND（默认 0），E7 正式报告按它算中位数和 P95。
set -euo pipefail
cd "$(dirname "$0")/.."
[ "$(id -u)" = 0 ] || { echo "要用 root 运行" >&2; exit 2; }
N_EXEC=${N_EXEC:-2000}
N_OPEN=${N_OPEN:-50000}
REPS=${REPS:-5}
RAW=${RAW:-}
ROUND=${ROUND:-0}
PIN=/sys/fs/bpf/tianshu-overhead
CG=/sys/fs/cgroup/tianshu-overhead-$$
TMP=$(mktemp -d)
mkdir "$CG"
WATCH=
cleanup() {
    [ -n "$WATCH" ] && kill "$WATCH" 2>/dev/null || true
    bin/tsbpf -pin "$PIN" unload >/dev/null 2>&1 || true
    rmdir "$CG" 2>/dev/null || true
    rm -rf "$TMP"
}
trap cleanup EXIT

# 在 cgroup 里跑一段命令，输出耗时（毫秒）
in_cg() { sh -c "echo \$\$ > $CG/cgroup.procs; exec $1"; }
t_exec() { in_cg "python3 -c 'import subprocess,time; t=time.perf_counter(); [subprocess.run([\"/bin/true\"]) for _ in range($N_EXEC)]; print((time.perf_counter()-t)*1000)'"; }
t_open() { in_cg "python3 -c 'import time; t=time.perf_counter(); [open(\"$TMP/f\",\"w\").close() for _ in range($N_OPEN)]; print((time.perf_counter()-t)*1000)'"; }
median() { sort -n | awk '{a[NR]=$1} END{print a[int((NR+1)/2)]}'; }
# 原样传过每次的耗时（毫秒）；给了 RAW 时顺手把每一次换算成每次操作的微秒数记下来
raw() {
    local mode=$1 wl=$2 n=$3 i=0 t
    while read -r t; do
        [ -n "$RAW" ] && awk -v r="$ROUND" -v m="$mode" -v w="$wl" -v i="$i" -v t="$t" -v n="$n" \
            'BEGIN{printf "%s,%s,%s,%d,%.4f\n", r, m, w, i, t*1000/n}' >> "$RAW"
        i=$((i + 1))
        echo "$t"
    done
}

measure() {
    local mode=$1 e o
    e=$(for _ in $(seq "$REPS"); do t_exec; done | raw "$mode" exec "$N_EXEC" | median)
    o=$(for _ in $(seq "$REPS"); do t_open; done | raw "$mode" open_write "$N_OPEN" | median)
    echo "$mode,exec,$N_EXEC,$e,$(awk -v t="$e" -v n="$N_EXEC" 'BEGIN{printf "%.2f", t*1000/n}')"
    echo "$mode,open_write,$N_OPEN,$o,$(awk -v t="$o" -v n="$N_OPEN" 'BEGIN{printf "%.3f", t*1000/n}')"
}

if [ -n "$RAW" ] && [ ! -s "$RAW" ]; then echo "round,mode,workload,i,us_per_op" > "$RAW"; fi
echo "mode,workload,n,total_ms,us_per_op"
measure off
bin/tsbpf -pin "$PIN" load > /dev/null
measure loaded_unmanaged
bin/tsbpf -pin "$PIN" manage "$CG" > /dev/null
bin/tsbpf -pin "$PIN" watch > /dev/null & WATCH=$!
measure loaded_managed
echo "# $(uname -r)，$(nproc) 核，REPS=$REPS 取中位数，$(date '+%F %T %Z')" >&2
