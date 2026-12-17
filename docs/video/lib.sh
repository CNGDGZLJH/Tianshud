# docs/video/lib.sh：录屏驱动（demo.sh、attack.sh）共用的小工具，在 oe 上由 bash source。
# 画面上看到的命令就是真正执行的命令：run 先逐字“敲”出来，再 eval 执行。
# mark 往终端里写一段 OSC 序列（终端和渲染器都不显示），带一段 JSON 和 oe 的时间戳，
# docs/video/render.py 据此切换画面（终端／观测面板）、换字幕、快进、插片头卡片。
TYPE_DELAY=${TYPE_DELAY:-0.025}
PROMPT=$'\e[1;32mroot@openEuler\e[0m:\e[1;34m~/tianshu\e[0m# '

mark() { printf '\e]1337;TSMARK=%s;%s\a' "$(printf '%s' "$1" | base64 -w0)" "$(date +%s.%N)"; }
# 字幕要留够阅读时间：约每秒 5 个汉字（字母、数字算半个）再加 1.5 秒。sub 换字幕前先把上一条的时间等够，
# run 执行完也等到当前字幕读完；hold [秒] 等到读完、且至少等这么多秒。
SUB_T0=0 SUB_NEED=0
_now() { date +%s.%N; }
_remain() { awk -v t0="$SUB_T0" -v need="$SUB_NEED" -v now="$(_now)" -v min="${1:-0}" 'BEGIN { r = t0 + need - now; if (r < min) r = min; printf "%.2f", r }'; }
hold() { sleep "$(_remain "${1:-0}")"; }
sub() {
    hold
    local s=$1 a=${1//[^[:ascii:]]/}
    SUB_NEED=$(awk -v n=$(( ${#s} - ${#a} )) -v a=${#a} 'BEGIN { printf "%.2f", 1.5 + (n + a / 2) / 5 }')
    SUB_T0=$(_now)
    mark "{\"sub\":\"$1\"}"
}
view() { mark "{\"view\":\"$1\"}"; }               # term 或 panel:<区块>
speed() { mark "{\"speed\":$1}"; }                 # 之后的画面按这个倍数快进，1 恢复
section() { mark "{\"section\":\"$1\"}"; }         # 左上角的段落标题
card() { mark "{\"card\":\"$1\",\"card2\":\"$2\",\"dur\":${3:-5}}"; }  # 插一张全屏卡片（不占终端时间）

type_cmd() {
    local s=$1 i
    printf '%s' "$PROMPT"
    for ((i = 0; i < ${#s}; i++)); do printf '%s' "${s:i:1}"; sleep "$TYPE_DELAY"; done
    sleep 0.4
    printf '\n'
}
run() { type_cmd "$1"; eval "$1"; hold "${PAUSE:-1.5}"; }
comment() { printf '\e[90m# %s\e[0m\n' "$*"; sleep 0.8; }   # 画面上的灰色注释行
