#!/bin/bash
# docs/video/record.sh：在 linux 上录一个视频并合成 mp4、srt。
#   bash docs/video/record.sh demo|attack [输出目录]
# 1. 把工作树同步到 oe 的 /root/an-video 并 make build；
# 2. demo 要截面板：oe 的 sshd 默认 AllowTcpForwarding no，临时改成 local 并 reload，录完改回（12.10 截图时同样做法）；
#    ssh -L 18088 转到 oe 上的 webpanel（8088），panel_cap.py 用 headless Chrome 每 0.5 秒截一张；
# 3. asciinema 录 ssh -tt oe 'flock … bash docs/video/<名字>.sh'（先 measure 共享锁、后 daemon 锁）；
# 4. render.py 合成。工具装在 ~/venvs/video（asciinema、pyte、pillow、websocket-client、imageio-ffmpeg）。
set -euo pipefail
WHICH=${1:?demo 或 attack}
cd "$(dirname "$0")/../.."
V=${VENV:-$HOME/venvs/video}
OUT=${2:-$HOME/video-out/$WHICH-$(date +%m%d-%H%M)}
mkdir -p "$OUT"
rsync -a --no-owner --no-group --chmod=Dgo-w,Fgo-w --exclude .git --exclude .venv --exclude bin ./ oe:/root/an-video/
ssh oe 'cd /root/an-video && ln -sfn /root/exp-venv .venv && export PATH=/usr/local/go/bin:$PATH GOFLAGS=-buildvcs=false && make build > /dev/null'

FWD=0 PIDS=()
cleanup() {
    for p in "${PIDS[@]}"; do kill "$p" 2> /dev/null || true; done
    wait 2> /dev/null || true
    if [ "$FWD" = 1 ]; then
        ssh oe "sed -i 's/^AllowTcpForwarding local\$/AllowTcpForwarding no/' /etc/ssh/sshd_config && systemctl reload sshd && grep -n '^AllowTcpForwarding' /etc/ssh/sshd_config" | sed 's/^/oe sshd 已改回：/'
        FWD=0
    fi
}
trap cleanup EXIT

if [ "$WHICH" = demo ]; then
    ssh oe "sed -i 's/^AllowTcpForwarding no\$/AllowTcpForwarding local/' /etc/ssh/sshd_config && systemctl reload sshd"
    FWD=1
    sleep 1
    ssh -N -o ExitOnForwardFailure=yes -L 18088:127.0.0.1:8088 oe & PIDS+=($!)
    "$V/bin/python" docs/video/panel_cap.py --url http://127.0.0.1:18088/ --out "$OUT/panel" > "$OUT/panel_cap.log" 2>&1 & PIDS+=($!)
fi

# oe 时钟减 linux 时钟（oe 是这台机器上的 KVM 虚拟机，时钟有固定偏差）
a=$(date +%s.%N); b=$(ssh oe 'date +%s.%N'); c=$(date +%s.%N)
CLOCK=$(python3 -c "print($b - ($a + $c) / 2)")
echo "$CLOCK" > "$OUT/clock.txt"

TERM=xterm-256color "$V/bin/asciinema" rec --overwrite -q --cols 124 --rows 28 -c \
    "ssh -tt oe 'cd /root/an-video && flock -s /root/oe-measure.lock flock /root/oe-daemon.lock bash docs/video/$WHICH.sh'" \
    "$OUT/$WHICH.cast" < /dev/null
cleanup

ARGS=(--cast "$OUT/$WHICH.cast" --clock "$CLOCK" --out "$OUT/$WHICH.mp4" --srt "$OUT/$WHICH.srt")
[ -d "$OUT/panel" ] && ARGS+=(--panel "$OUT/panel")
"$V/bin/python" docs/video/render.py "${ARGS[@]}"
echo "输出在 $OUT"
