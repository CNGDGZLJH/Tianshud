#!/usr/bin/env bash
# scripts/vllm-3090.sh：在 annan-3090 上按需起停 vLLM（规划书 2.1 节、6.9 节第 7 步）。
#
# 脚本在 3090 上执行。仓库不在 3090 上时，从开发机经 ssh 把脚本喂过去：
#   ssh annan-3090 'bash -s -- start'  < scripts/vllm-3090.sh
#   ssh annan-3090 'bash -s -- status' < scripts/vllm-3090.sh
#   ssh annan-3090 'bash -s -- stop'   < scripts/vllm-3090.sh
# 覆盖参数时把环境变量写在远端命令里：
#   ssh annan-3090 'VLLM_GPU=4 VLLM_MAX_LEN=16384 bash -s -- start' < scripts/vllm-3090.sh
#
# 3090 是多人共用的 8 卡服务器：按需启动、用完就停，不要长期占卡。
set -euo pipefail

VLLM_ENV=${VLLM_ENV:-/data4/annan/workspace/agent_recovery/envs/agrec}   # 现成的 conda 环境，只用不改
VLLM_MODEL=${VLLM_MODEL:-/data4/annan/workspace/agent_recovery/models/Qwen3-8B-AWQ}
VLLM_NAME=${VLLM_NAME:-qwen3-8b}            # --served-model-name，请求里的 model 字段
VLLM_HOST=${VLLM_HOST:-127.0.0.1}           # 只听本机，开发机经 SSH 端口转发访问
VLLM_PORT=${VLLM_PORT:-18000}               # 3090 的 127.0.0.1:8000 已被别人的服务占用
VLLM_GPU=${VLLM_GPU:-auto}                  # auto：挑空闲显存最多的一张卡
VLLM_GPU_UTIL=${VLLM_GPU_UTIL:-auto}        # auto：min(0.6, 剩余显存的 85%)
VLLM_MAX_LEN=${VLLM_MAX_LEN:-32768}         # --max-model-len
VLLM_TOOL_PARSER=${VLLM_TOOL_PARSER-hermes}  # 工具调用解析器（Qwen3 用 hermes）；设为空则不开工具调用
VLLM_WAIT=${VLLM_WAIT:-600}                 # start 最多等多少秒服务就绪
VLLM_EXTRA=${VLLM_EXTRA:-}                  # 追加给 vllm serve 的参数
VLLM_LOG_DIR=${VLLM_LOG_DIR:-$HOME/tianshu-vllm}

PIDFILE=$VLLM_LOG_DIR/vllm.pid
LOG=$VLLM_LOG_DIR/vllm.log
URL=http://$VLLM_HOST:$VLLM_PORT

die() { echo "错误：$*" >&2; exit 1; }

running_pid() { # 打印正在运行的 vLLM 的进程号，没在跑就返回 1
  [[ -f $PIDFILE ]] || return 1
  local pid
  pid=$(cat "$PIDFILE")
  kill -0 "$pid" 2>/dev/null || return 1
  echo "$pid"
}

pick_gpu() { # 打印“卡号 空闲MiB 总量MiB”，卡号为 auto 时选空闲最多的
  local q
  q=$(nvidia-smi --query-gpu=index,memory.free,memory.total --format=csv,noheader,nounits) ||
    die "nvidia-smi 失败"
  if [[ $VLLM_GPU == auto ]]; then
    echo "$q" | tr -d ' ' | sort -t, -k2,2nr | head -1 | tr ',' ' '
  else
    echo "$q" | tr -d ' ' | awk -F, -v g="$VLLM_GPU" '$1 == g { print $1, $2, $3 }' | grep . ||
      die "没有编号为 $VLLM_GPU 的卡"
  fi
}

kv_lines() { # 启动日志里关于 KV cache 容量的几行
  grep -E 'GPU KV cache size|Maximum concurrency|# GPU blocks|prefix caching' "$LOG" 2>/dev/null | tail -4 || true
}

cmd_start() {
  if pid=$(running_pid); then
    echo "vLLM 已在运行（pid $pid，$URL），先 stop 再 start"
    return 0
  fi
  [[ -x $VLLM_ENV/bin/python ]] || die "找不到 $VLLM_ENV/bin/python"
  [[ -f $VLLM_MODEL/config.json ]] || die "找不到模型 $VLLM_MODEL"
  if ss -ltn | awk '{print $4}' | grep -qx "$VLLM_HOST:$VLLM_PORT"; then
    die "$VLLM_HOST:$VLLM_PORT 已被占用，换一个 VLLM_PORT"
  fi

  local gpu free total util
  read -r gpu free total < <(pick_gpu)
  if [[ $VLLM_GPU_UTIL == auto ]]; then
    # vLLM 的 --gpu-memory-utilization 是占整卡总显存的比例；不超过剩余显存的 85%，最多 0.6
    util=$(awk -v f="$free" -v t="$total" 'BEGIN { u = 0.85 * f / t; if (u > 0.6) u = 0.6; printf "%.2f", int(u * 100) / 100 }')
  else
    util=$VLLM_GPU_UTIL
  fi
  awk -v u="$util" 'BEGIN { exit !(u >= 0.35) }' ||
    die "GPU $gpu 只剩 ${free} MiB，算出的利用率 $util 太小（8B AWQ 至少要 0.35），换一张卡或稍后再试"

  # 请求里带 tools（SDK 的 llm(ctx, tools=...)）时，vLLM 要求打开自动工具选择，否则返回 400
  local tool_args=()
  [[ -n $VLLM_TOOL_PARSER ]] && tool_args=(--enable-auto-tool-choice --tool-call-parser "$VLLM_TOOL_PARSER")

  mkdir -p "$VLLM_LOG_DIR"
  [[ -f $LOG ]] && mv "$LOG" "$LOG.prev"
  echo "GPU $gpu：空闲 ${free}/${total} MiB，--gpu-memory-utilization $util"
  # shellcheck disable=SC2086  # VLLM_EXTRA 需要按空格拆成多个参数
  # --enable-prompt-tokens-details 让 usage 带 prompt_tokens_details.cached_tokens（网关和 B0 都按它记命中）；
  # vLLM 0.8.5 的 V1 引擎还不填这个数（12.03 实测为空，0.9 起才有），在那之前命中数从 /metrics 取（bench/vllm_metrics.py）
  # 用 python -m 而不是 bin/vllm：环境整体搬过目录，bin/vllm 的 shebang 还指向旧路径
  PATH=$VLLM_ENV/bin:$PATH CUDA_DEVICE_ORDER=PCI_BUS_ID CUDA_VISIBLE_DEVICES=$gpu \
    setsid nohup "$VLLM_ENV/bin/python" -m vllm.entrypoints.cli.main serve "$VLLM_MODEL" \
    --served-model-name "$VLLM_NAME" \
    --host "$VLLM_HOST" --port "$VLLM_PORT" \
    --gpu-memory-utilization "$util" \
    --max-model-len "$VLLM_MAX_LEN" \
    --enable-prefix-caching \
    --enable-prompt-tokens-details \
    "${tool_args[@]}" \
    $VLLM_EXTRA \
    >"$LOG" 2>&1 </dev/null &
  echo $! >"$PIDFILE"
  echo "$gpu" >"$VLLM_LOG_DIR/vllm.gpu"
  echo "已启动 pid $(cat "$PIDFILE")，日志 $LOG，等待就绪（最多 ${VLLM_WAIT}s）..."

  local t=0
  until curl -sf -m 2 "$URL/v1/models" >/dev/null; do
    running_pid >/dev/null || { tail -30 "$LOG" >&2; die "vLLM 启动失败，日志见 $LOG"; }
    ((t += 5)) && ((t <= VLLM_WAIT)) || die "等了 ${VLLM_WAIT}s 还没就绪，日志见 $LOG（服务仍在启动，可稍后 status 或 stop）"
    sleep 5
  done
  echo "就绪：$URL（model=$VLLM_NAME），用了约 ${t}s"
  kv_lines
}

cmd_stop() {
  local pid
  if ! pid=$(running_pid); then
    echo "vLLM 没在运行"
    rm -f "$PIDFILE"
    return 0
  fi
  # setsid 让 vLLM 自成一个进程组，连同引擎子进程一起停
  kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid"
  for _ in $(seq 30); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 1
  done
  if kill -0 "$pid" 2>/dev/null; then
    echo "30s 内没退出，强制结束"
    kill -KILL -- "-$pid" 2>/dev/null || kill -KILL "$pid"
  fi
  rm -f "$PIDFILE"
  echo "已停止（pid $pid）"
}

cmd_status() {
  local pid
  if pid=$(running_pid); then
    echo "运行中：pid $pid，GPU $(cat "$VLLM_LOG_DIR/vllm.gpu" 2>/dev/null || echo ?)，$URL"
    if curl -sf -m 3 "$URL/v1/models" >/dev/null; then echo "接口：就绪"; else echo "接口：还没就绪"; fi
    kv_lines
  else
    echo "没在运行"
  fi
  echo "-- 本账号在 GPU 上的进程："
  nvidia-smi --query-compute-apps=gpu_uuid,pid,used_memory --format=csv,noheader 2>/dev/null |
    while IFS=, read -r _ p m; do
      p=${p// /}
      [[ $(ps -o user= -p "$p" 2>/dev/null) == "$USER" ]] && echo "  pid $p 占 ${m# }"
    done
  return 0
}

case ${1:-} in
  start) cmd_start ;;
  stop) cmd_stop ;;
  status) cmd_status ;;
  *) echo "用法：$0 start|stop|status（参数见脚本开头的环境变量）" >&2; exit 2 ;;
esac
