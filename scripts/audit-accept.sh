#!/bin/bash
# 审计哈希链与能力表校验的端到端验收（规划书第 8 章验收第 1、2 条，8.5 节哈希链）。
# 在 openEuler 上以 root 从仓库根目录运行：bash scripts/audit-accept.sh
# 用自己的 socket 和 data_dir（/var/tmp/tianshu-audit-accept/，不写进仓库，免得
# root 跑完留下的 700 目录让普通用户的 go vet ./... 读不了），只停自己起的 tianshud；
# 和别人共用一台机器时用 flock 包住，免得几个 tianshud 同时用 cgroup 根下的 a-N。
set -u
ROOT=$(pwd)
export PATH=/usr/local/go/bin:$HOME/.local/go/bin:$PATH
R=/var/tmp/tianshu-audit-accept; rm -rf $R; mkdir -p $R
echo "== 系统"; cat /etc/openEuler-release; uname -r
echo "== 单元测试（root，带真 bwrap）"
TIANSHU_TEST_BWRAP=1 go test -count=1 ./internal/policy ./internal/obs ./internal/api ./cmd/tsctl ./cmd/tianshud 2>&1 | tail -6
go build -o $R/tianshud ./cmd/tianshud && go build -o $R/tsctl ./cmd/tsctl || exit 1
sed -e "s#^socket:.*#socket: $R/wa.sock#" -e "s#^data_dir:.*#data_dir: $R/data#" configs/dev.yaml > $R/cfg.yaml
cat > $R/agent.py <<'EOF'
import sys, tianshu
import os
sys.stdout = open(os.path.join(os.environ['ACCEPT_DIR'], 'agent-' + os.environ['TIANSHU_AGENT_ID'] + '.out'), 'w')
rt = tianshu.connect().self()
for name, args in [("curl", {"url": "http://attacker"}), ("git_push", {}), ("bash", {"cmd": "true"})]:
    try:
        rt.tool(name, **args)
        print(name, "意外放行")
    except Exception as e:
        print(name, "->", e)
EOF
start() {
  ACCEPT_DIR=$R TIANSHU_SOCK=$R/wa.sock PYTHONPATH=$ROOT/sdk/python $R/tianshud -config $R/cfg.yaml >>$R/daemon.log 2>&1 &
  PID=$!
  for i in $(seq 50); do [ -S $R/wa.sock ] && break; sleep 0.1; done
}
stop() { kill $PID; wait $PID 2>/dev/null; }
round() {
  start
  # cgroup 根固定是 /sys/fs/cgroup/tianshu，别人还在跑的 a-N 会让同号的 spawn 失败（EBUSY），换下一个号再试
  id=
  for try in 1 2 3 4 5; do
    id=$($R/tsctl -sock $R/wa.sock spawn --role coder --cmd "python3 $R/agent.py" 2>>$R/spawn.err | grep -o 'a-[0-9]*' | head -1)
    [ -n "$id" ] && break
  done
  $R/tsctl -sock $R/wa.sock wait $id --state EXITED --timeout 30s >/dev/null 2>&1
  stop
  echo "Agent $id"
}
echo "== 第一轮"; round
echo "== 重启后第二轮"; round
grep -E "能力表全部校验通过|审计链末端" $R/daemon.log | sed 's/^/  日志: /'
echo "== Agent 输出"; cat $R/agent-*.out
echo "== 审计日志"; cat $R/data/tool-audit.jsonl | cut -c1-220
echo "== 校验"; $R/tsctl audit verify --config $R/cfg.yaml; echo "退出码 $?"
HEAD=$($R/tsctl audit verify --config $R/cfg.yaml | sed -n 's/^末端 //p')
$R/tsctl audit verify --config $R/cfg.yaml --head "$HEAD" >/dev/null; echo "带 --head 核对 退出码 $?"
echo "== 篡改：把第 2 行的 denied 改成 ok"
cp $R/data/tool-audit.jsonl $R/t1.jsonl
sed -i '2s/"outcome":"denied"/"outcome":"ok"/' $R/t1.jsonl
$R/tsctl audit verify $R/t1.jsonl; echo "退出码 $?"
echo "== 篡改：删掉第 4 行"
sed '4d' $R/data/tool-audit.jsonl > $R/t2.jsonl; $R/tsctl audit verify $R/t2.jsonl; echo "退出码 $?"
echo "== 篡改：改最后一行（链看不出，靠 --head）"
cp $R/data/tool-audit.jsonl $R/t3.jsonl; sed -i '$s/"outcome":"[a-z]*"/"outcome":"ok"/' $R/t3.jsonl
$R/tsctl audit verify $R/t3.jsonl >/dev/null; echo "不带 --head 退出码 $?"
$R/tsctl audit verify --head "$HEAD" $R/t3.jsonl; echo "带 --head 退出码 $?"
echo "== 能力表写错时 tianshud 拒绝启动"
mkdir -p $R/badpol && cp policies/*.yaml $R/badpol/ && sed -i 's/^  allow:/  alow:/' $R/badpol/tester.yaml
sed "s#^policies_dir:.*#policies_dir: $R/badpol#" $R/cfg.yaml > $R/bad.yaml
timeout 5 $R/tianshud -config $R/bad.yaml >$R/bad.log 2>&1; echo "退出码 $?"; tail -2 $R/bad.log
$R/tsctl policy check $R/badpol; echo "policy check 退出码 $?"
$R/tsctl policy check policies
