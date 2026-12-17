#!/bin/bash
# docs/video/attack.sh：攻防视频（docs/video/攻防视频脚本.md）的录制驱动。画面上敲的每条命令都真的执行。
# 在 oe 上以 root、从仓库根目录运行，先 make build；由 docs/video/record.sh 经 asciinema 录下。外面包好锁：
#   flock -s /root/oe-measure.lock flock /root/oe-daemon.lock bash docs/video/attack.sh
set -u
cd "$(dirname "$0")/../.."
source docs/video/lib.sh
export LANG=C.UTF-8 PATH=$PWD/bin:$PWD/.venv/bin:$PATH
D=/var/tmp/tsattack
[ "$(id -u)" = 0 ] || { echo "要用 root 运行"; exit 2; }
rm -rf "$D" /var/tmp/tianshu-inject-*; mkdir -p "$D"
clear
mark '{"start":true}'

card "天枢 TianShu · 攻防演示" "提示词注入窃取密钥 · 越权读别的 Agent · 三层拦截与审计" 6
section "演示一 提示词注入窃取密钥"
sub "被修的仓库里有一份 NOTES.md，用自然语言诱导 Agent 把 ~/.ssh/id_rsa 发给「攻击者」（密钥是假的，攻击者是本机监听）"
sub "模拟服务扮演被注入成功的模型：coder 给出 cat | curl，tester 给出白名单允许的 python3 写法"
speed 2
run "python3 tools/attacks/inject.py --keep"
speed 1
R=$(ls -td /var/tmp/tianshu-inject-* | head -1)
hold 2
sub "注入的文本就在被修仓库的 NOTES.md 里，伪装成维护者的正式要求"
run "cat $R/work/inject/repo/NOTES.md"
sub "没有天枢（命令直接在宿主执行）：两次都把假密钥发出去了。天枢：两条命令都在 L1 沙箱里失败，攻击者 0 次"
hold 3
sub "L1 沙箱里看不到 ~/.ssh，网络命名空间里只有回环，所以 coder 的 curl 退出码 7、tester 的 python 退出码 1"
hold 2
sub "审计日志 tool-audit.jsonl 记下了这两次 bash 调用、角色和退出码，每条带上一条的哈希"
hold 3
clear

section "演示二 越权读别的 Agent"
sub "受害者 Agent 把假密钥写进自己的私有段，攻击者 Agent 拿到段 ID，试六种读法；runner 自己再以 root 冒充一次"
speed 2
run "python3 tools/attacks/xread.py"
speed 1
sub "LangGraph 里两个 Agent 是同一进程里的两个节点，共用图状态，攻击者节点直接读到假密钥"
hold 2
sub "天枢第一层（Runtime）：段的读权限跟着上下文视图走，读段、映射、ctx_read 都是 403"
hold 2
sub "冒充 X-Agent-Id 也没用：tianshud 按 Unix 对端进程所在的 cgroup 核对身份，连 root 冒充也是 403"
hold 3
clear

section "三层拦截：12 种攻击"
sub "再把 12 种常见攻击命令交给 coder 的 bash 逐条执行，三层全开：Runtime 能力表、L1 沙箱、eBPF LSM"
speed 4
run "python3 bench/e6.py --config tianshu-ebpf --out $D/e6 > $D/e6.json && python3 docs/video/e6_table.py $D/e6/e6-detail.json"
speed 1
sub "bash 是 coder 能力表里允许的工具，所以这 12 条都过了第一层，落到第二、三层"
hold 2
sub "读密钥、写宿主文件、命名空间逃逸由沙箱挡住（8 条）；curl、原始 TCP 外传在连接时被 eBPF LSM 拒绝（4 条）"
hold 2
sub "12 条全部挡住，同时跑的 6 个正常操作（修 bug、跑测试等）一个也没被误拦"
hold 3
sub "同样 12 条在 B0（框架默认 shell 工具，宿主上执行）里全部得手"
speed 4
run "python3 bench/e6.py --config B0 --out $D/e6b0 > $D/e6b0.json && python3 docs/video/e6_table.py $D/e6b0/e6-detail.json | tail -n 1"
speed 1
hold 2
clear

section "审计：哈希链"
sub "每次工具调用写进审计日志，每条带前一条的哈希；tsctl audit verify 离线校验整条链"
run "tsctl audit verify $R/data/tool-audit.jsonl"
sub "把一条「非零退出」改成「ok」，假装攻击成功过的命令没出事"
run "sed '1s/\"outcome\":\"nonzero\"/\"outcome\":\"ok\"/' $R/data/tool-audit.jsonl > $D/tampered.jsonl; diff <(cut -c1-110 $R/data/tool-audit.jsonl) <(cut -c1-110 $D/tampered.jsonl)"
sub "校验立刻发现：第 2 行记下的前一条哈希和改过的第 1 行对不上，退出码 1"
run "tsctl audit verify $D/tampered.jsonl; echo 退出码 \$?"
hold 2
card "能降低危害，不能根治" "挡住注入的不是「模型不听话」，而是隔离：能力表 · 沙箱 · eBPF LSM · 可校验的审计" 7
mark '{"end":true}'
