#!/bin/bash
# docs/video/demo.sh：演示视频（docs/video/演示视频脚本.md）的录制驱动。画面上敲的每条命令都真的执行。
# 在 oe 上以 root、从仓库根目录运行，先 make build；由 docs/video/record.sh 经 asciinema 录下。
# oe 是几路共用的，外面要包好锁（先 measure 后 daemon）：
#   flock -s /root/oe-measure.lock flock /root/oe-daemon.lock bash docs/video/demo.sh
# 用的 socket、端口、数据目录都是自己的：/run/tianshu/demo.sock、8915/8916、/var/tmp/tsdemo，面板 8088。
set -u
cd "$(dirname "$0")/../.."
source docs/video/lib.sh
export LANG=C.UTF-8 PATH=$PWD/bin:$PWD/.venv/bin:$PATH TIANSHU_SOCK=/run/tianshu/demo.sock
D=/var/tmp/tsdemo
SLOW=${SLOW:-10}
[ "$(id -u)" = 0 ] || { echo "要用 root 运行"; exit 2; }

# ---------- 准备（不入镜） ----------
pkill -f "tianshud -config $D/" 2>/dev/null; pkill -f "webpanel.py --socket /run/tianshu/demo.sock" 2>/dev/null
rm -rf "$D"; mkdir -p "$D/work" "$D/data" "$D/data2" /run/tianshu; rm -f "$TIANSHU_SOCK"
sed -e "s|^m1_workroot:.*|m1_workroot: $D/work|" -e "s|^data_dir:.*|data_dir: $D/data|" \
    -e "s|127.0.0.1:8900|127.0.0.1:8915|" configs/m1.yaml > "$D/m1.yaml"
sed -e "s#^socket:.*#socket: $TIANSHU_SOCK#" -e "s#^data_dir:.*#data_dir: $D/data2#" \
    -e "s#127.0.0.1:8900#127.0.0.1:8916#" configs/dev.yaml > "$D/dev.yaml"
python3 docs/video/slow_mock.py --slow "$SLOW" --port 8915 --script tools/scripts/swe_planner.json \
    --script tools/scripts/swe_coder.json --script tools/scripts/swe_tester.json \
    --script tools/scripts/swe_reviewer.json > "$D/mock.log" 2>&1 &
python3 tools/mock_llm.py --no-delay --port 8916 > "$D/mock2.log" 2>&1 &
cleanup() {
    for id in $(tsctl ps 2>/dev/null | awk 'NR>1{print $1}'); do tsctl kill "$id" >/dev/null 2>&1; done
    pkill -f "tianshud -config $D/" 2>/dev/null
    pkill -f "webpanel.py --socket /run/tianshu/demo.sock" 2>/dev/null
    pkill -f "slow_mock.py --slow $SLOW --port 8915" 2>/dev/null
    pkill -f "mock_llm.py --no-delay --port 8916" 2>/dev/null
    wait 2>/dev/null
}
trap cleanup EXIT
sleep 1
clear
mark '{"start":true}'

# ---------- 1 启动 ----------
card "天枢 TianShu" "面向多智能体的 OS 级 Agent Runtime · 功能演示" 6
section "1 启动"
sub "演示环境：openEuler 24.03 LTS SP3 虚拟机。模型用模拟服务，延迟放慢 ${SLOW} 倍，便于看清状态变化"
run "cat /etc/openEuler-release; uname -r"
sub "天枢是一个守护进程 tianshud 加一组接口；Agent 程序通过 SDK 经 Unix socket 和它说话"
run "tianshud -config $D/m1.yaml > $D/tianshud.log 2>&1 &"
for _ in $(seq 50); do tsctl ps >/dev/null 2>&1 && break; sleep 0.1; done
run "head -n 5 $D/tianshud.log | cut -c1-118"
sub "观测面板：一个 Python 小服务从 tianshud 读数据，经 SSE 推给浏览器"
run "python3 tools/webpanel.py --socket \$TIANSHU_SOCK --port 8088 > $D/panel.log 2>&1 &"
sleep 1
sub "每个角色有一份能力表：能调哪些工具、沙箱级别、文件视图、审计级别；启动时逐份校验"
run "cat configs/m1-policies/coder.yaml"
run "tsctl policy check configs/m1-policies"
sub "现在还没有 Agent"
run "tsctl ps"
view "panel:full"
sub "浏览器里打开面板：Agent 列表、任务 DAG、安全面板、时间线，此刻都是空的"
hold 4
view "term"

# ---------- 2 场景一 ----------
section "2 场景一：四个 Agent 修 bug"
sub "提交场景一的两个任务（humanize、toolz 各一个 bug）；Planner 接手后派生 Coder、Tester、Reviewer"
run "for t in humanize-001 toolz-001; do python3 scenarios/swe/run.py --task \$t --workroot $D/work --header --keep > $D/\$t.csv 2> $D/\$t.err & done"
sub "tsctl ps：每个 Agent 是一个进程、一个 cgroup，状态在 THINKING、ACTING、WAITING 之间切换"
PAUSE=0.3 run "timeout --foreground 14 watch -t -n 1 tsctl ps"
clear
sub "tsctl tree：Planner 是父进程，三个角色是它派生的子 Agent"
run "tsctl tree"
( sleep 2
  view "panel:agents"; sub "面板 Agent 列表：状态一变那一行就闪一下；右边是 token、前缀缓存命中率、模型和工具调用次数"; hold 8
  view "panel:timeline"; sub "时间线：每个 Agent 一行，蓝色是思考，紫色是等待子 Agent 或消息；菱形是工具调用，圆点是模型调用"; hold 8
  view "panel:dag"; sub "任务 DAG：节点颜色是任务状态（蓝色运行中），粗边框是关键路径"; hold 2
  view "panel:timeline"; sub "Coder 改完代码交给 Tester 跑测试，Tester 通过后 Reviewer 审查，最后 Planner 汇总；时间线一路往右长"; hold 2
  view "panel:full"; sub "面板全貌：8 个 Agent、两个任务，等它们跑完"; hold) &
BG=$!
run "while pgrep -f \"workroot $D/work\" > /dev/null; do sleep 1; done; tsctl tasks"
wait "$BG" 2>/dev/null
sleep 4
view "panel:full"
sub "两个任务都完成：DAG 节点变绿，Agent 全部退出，时间线停在终态"
hold 5
view "term"
sub "隐藏测试判定成败：两个任务都修好了（成功 1），每个任务 4 个 Agent；Agent 之间交接只传句柄，消息不到 1 KB"
run "python3 docs/video/swe_result.py $D/humanize-001.csv $D/toolz-001.csv"
run "tsctl ps"

# ---------- 3 上下文 ----------
section "3 上下文共享与换出"
pkill -f "webpanel.py --socket /run/tianshu/demo.sock" 2>/dev/null
sub "上下文管理器：换用默认配置（稳定前缀布局、大结果换出）重启 tianshud"
run "pkill -f 'tianshud -config $D/m1.yaml'; sleep 1; tianshud -config $D/dev.yaml > $D/tianshud2.log 2>&1 &"
for _ in $(seq 50); do tsctl ps >/dev/null 2>&1 && break; sleep 0.1; done
sub "两个任务：3 个 Agent 的视图里放同一份仓库说明；另一个 Agent 读一份 50 KB 的测试日志"
run "python3 docs/video/ctx_demo.py $D/ctx"
read -r KID SWAP < "$D/ctx/ids"
sub "tsctl ctx：仓库说明是共享段，三个 Agent 引用（REFS 3），系统提示四个 Agent 共用（REFS 4），正文全局只存一份"
run "tsctl ctx $KID"
sub "50 KB 的日志超过 2000 token，视图里只放一个约 377 token 的存根，全文换出到另一个段里"
run "tsctl ctx $SWAP"
sub "视图按稳定前缀布局排：系统提示、共享段在前，私有内容在后，几个 Agent 的请求开头一字不差，便于命中前缀缓存"
hold 2
sub "要看哪几行，按存根里的段 ID 用 ctx_read 换入"
run "cat $D/ctx/swap.txt | cut -c1-120"
run "touch $D/ctx/release"
sleep 2
run "pkill -f 'tianshud -config $D/dev.yaml'"

# ---------- 4 L3 ----------
section "4 L3 沙箱：快照与回滚"
sub "L3：coder 的 bash 在 Firecracker microVM 里执行；执行前打快照，rm -rf / 之后自动回滚"
speed 2
run "N=3 scripts/l3-accept.sh"
speed 1
sub "where：bash 跑在 6.1 的 guest 内核里，宿主的 ~/.ssh 和 tianshud 的 socket 在 VM 里都看不到"
hold 2
sub "rmrf：命令删光了 /work/repo，天枢判定为破坏性操作，把 microVM 回滚到执行前的快照，之后 pytest 照常 2 passed"
hold 2
sub "第二部分：池里常备 4 台，从金快照恢复；连续 3 个 Agent 各分到一台，每次 30 ms 左右，没有现场冷启动"
hold 2

# ---------- 5 故障 ----------
section "5 故障注入与监督树"
sub "tsctl chaos：kill、oom、hang、rmrf、llm、daemon 六种注入；每次都检查旁观的 Agent 不受影响"
speed 1.5
run "scripts/chaos-demo.sh"
speed 1
sub "kill：被杀的 Agent 由监督树重启（RESTARTS 加 1）；oom：只在受害者自己的 cgroup 里触发 OOM"
hold 2
sub "hang：冻结 cgroup，下个采样周期判挂起交监督者；rmrf：沙箱里删光，宿主工作目录指纹不变；llm：30% 返回 503"
hold 2
sub "daemon：tianshud 自己被 kill -9，Agent 进程不跟着死；重新拉起后旁观者状态照旧"
hold 2
hold
card "天枢 TianShu" "Agent 即进程 · 上下文即内存 · 工具调用即系统调用 · 模型即设备" 6
mark '{"end":true}'
