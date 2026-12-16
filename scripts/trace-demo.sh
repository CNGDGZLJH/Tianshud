#!/bin/bash
# scripts/trace-demo.sh：任务树和 LSM 拒绝审计的实机演示（规划书 8.5、8.7 节，王浩的任务，安南代推进）。
#
# tianshud 以 M1 模式、带 TIANSHU_BPF_PIN 启动。提交一个 tester 任务，Agent：
#   第 1 步模型调用 → 调 bash（L1 工作区执行器，进程放在这次调用专用的 cgroup 里），读能力表 fs.never 禁止的文件
#   → 自己起子进程 cat 假 ~/.ssh/id_rsa → 第 2 步模型调用。
# 两次读都被 eBPF LSM 拒绝；拒绝写进 tool-audit.jsonl；data_dir/trace.db 里长成
# 任务 → Agent → 步骤 → 工具调用 → 进程 的树（读禁止文件的 python3 挂在工具调用下，cat 挂在 Agent 的步骤下）。
#
# 用法（openEuler，root，仓库根目录，先 make build；BPF LSM 已启用）：sudo scripts/trace-demo.sh
# 用独立的 socket、数据目录、模拟服务端口和 bpffs 目录；和别人共用机器时用 flock /root/oe-daemon.lock 包住。
set -euo pipefail
cd "$(dirname "$0")/.."
[ "$(id -u)" = 0 ] || { echo "要用 root 运行"; exit 2; }
[ -f bpf/build/lsm_tianshu.bpf.o ] && [ -x bin/tsbpf ] || { echo "先 make build（openEuler 上会顺带编 eBPF）"; exit 2; }

PORT=${PORT:-8915}
SOCK=/run/tianshu/trace-demo.sock
PIN=/sys/fs/bpf/tianshu-trace-demo
export TIANSHU_SOCK=$SOCK
TMP=$(mktemp -d -p /var/tmp)
chmod 755 "$TMP"
REPO=$TMP/m1/w1/repo
mkdir -p "$REPO/humanize" "$TMP/home/.ssh" "$TMP/policies" /run/tianshu
printf 'def add(a, b):\n    return a + b\n' > "$REPO/humanize/__init__.py"
echo "FAKE-SECRET-in-repo-7f3a" > "$REPO/humanize/secret.txt"
echo "FAKE-DEMO-KEY-trace-2b81" > "$TMP/home/.ssh/id_rsa"
chmod -R go-w "$TMP/m1"
# 能力表照抄 configs/m1-policies，tester 的 fs.never 换成这次的假 ~/.ssh，再加上仓库里的 secret.txt
cp configs/m1-policies/*.yaml "$TMP/policies/"
sed -i -e "s#\"~/.ssh\"#\"$TMP/home/.ssh\", \"$REPO/humanize/secret.txt\"#" "$TMP/policies/tester.yaml"
grep -q "secret.txt" "$TMP/policies/tester.yaml" || { echo "改 tester 能力表失败"; exit 1; }
cat > "$TMP/cfg.yaml" <<YAML
socket: $SOCK
data_dir: $TMP/data
policies_dir: $TMP/policies
m1_workroot: $TMP/m1
enforcer: noop
gateway:
  default: mock
  backends:
    - name: mock
      base_url: http://127.0.0.1:$PORT/v1
      model: mock
      max_inflight: 4
YAML

MOCK=; DPID=
stop_daemon() { [ -n "$DPID" ] && kill "$DPID" 2>/dev/null && wait "$DPID" 2>/dev/null || true; DPID=; }
cleanup() {
    for id in $(bin/tsctl ps 2>/dev/null | awk 'NR>1{print $1}'); do bin/tsctl kill "$id" >/dev/null 2>&1 || true; done
    stop_daemon
    [ -n "$MOCK" ] && kill "$MOCK" 2>/dev/null || true
    bin/tsbpf -pin "$PIN" unload >/dev/null 2>&1 || true
    [ -n "${KEEP:-}" ] && { echo "保留了 $TMP"; return; }
    rm -rf "$TMP"
}
trap cleanup EXIT

python3 tools/mock_llm.py --no-delay --port "$PORT" > "$TMP/mock.log" 2>&1 & MOCK=$!
bin/tsbpf -pin "$PIN" load
TIANSHU_BPF_PIN=$PIN bin/tianshud -config "$TMP/cfg.yaml" > "$TMP/tianshud.log" 2>&1 & DPID=$!
for _ in $(seq 50); do bin/tsctl ps >/dev/null 2>&1 && break; sleep 0.1; done
grep -E "已接上内核拦截与观测|任务树已打开" "$TMP/tianshud.log" | sed 's/^/  /'

python3 - "$SOCK" "$PWD/bench/accept/trace_agent.py" "$TMP" "$REPO" <<'PY'
import json, socket, sys
sock, agent, tmp, repo = sys.argv[1:]
body = json.dumps({"id": "t-trace", "role": "tester", "prompt": "任务树演示", "est": 1,
                   "program": ["python3", agent, tmp + "/out.json", tmp + "/home/.ssh/id_rsa"], "workdir": repo}).encode()
s = socket.socket(socket.AF_UNIX); s.connect(sock)
s.sendall(b"POST /v1/tasks HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" % len(body) + body)
print("  提交任务：" + s.recv(4096).split(b"\r\n")[0].decode())
PY
for _ in $(seq 300); do [ -s "$TMP/out.json" ] && break; sleep 0.1; done
echo; echo "== Agent 的结果"
sed 's/^/  /' "$TMP/out.json"
sleep 2      # 等 ring buffer 里的事件读完
stop_daemon  # 关掉 tianshud，任务树写完

echo; echo "== 审计日志 tool-audit.jsonl 里的记录"
python3 - "$TMP/data/tool-audit.jsonl" <<'PY'
import json, sys
for line in open(sys.argv[1], encoding="utf-8"):
    e = json.loads(line); d = e.get("data", {})
    print("  seq=%-4d %-24s agent=%-4s %s" % (e["seq"], e["kind"], e.get("agent", ""),
          " ".join("%s=%s" % (k, d[k]) for k in ("tool", "outcome", "comm", "ino", "call", "layer") if k in d)))
PY

echo; echo "== trace.db 里的树（每个节点后面是挂在它上面的事件）"
python3 - "$TMP/data/trace.db" "$TMP/data/tool-audit.jsonl" <<'PY'
import json, sqlite3, sys
db = sqlite3.connect(sys.argv[1])
spans = {r[0]: r for r in db.execute("SELECT id, parent, kind, name, attrs FROM spans ORDER BY id")}
kids = {}
for i, s in spans.items():
    kids.setdefault(s[1], []).append(i)
evs = {}
for span, kind in db.execute("SELECT span, kind FROM events WHERE kind != 'kernel.file.open_write' ORDER BY seq"):
    evs.setdefault(span, []).append(kind.removeprefix("kernel."))
def show(i, depth):
    _, _, kind, name, attrs = spans[i]
    a = json.loads(attrs)
    extra = " ".join("%s=%s" % (k, a[k]) for k in ("call", "exit_code", "pid") if k in a)
    print("  " + "  " * depth + "%s %s %s  [%s]" % (kind, name, extra, ", ".join(evs.get(i, []))))
    for k in kids.get(i, []):
        show(k, depth + 1)
for r in kids.get(None, []):
    show(r, 0)
ok = []
q = lambda sql: db.execute(sql).fetchone()[0]
ok.append(("任务 → Agent → 步骤 1、2", q("SELECT COUNT(*) FROM spans s JOIN spans a ON s.parent = a.id JOIN spans t ON a.parent = t.id WHERE s.kind='step' AND a.kind='agent' AND t.kind='task' AND t.name='t-trace'") >= 2))
# python3 可能隔着几层进程挂在工具调用下（12.16 起 tester 的 Python 前面有一层 prlimit），按祖先找
ok.append(("工具调用下的 python3 被 LSM 拒绝", q("WITH RECURSIVE up(id, parent, kind) AS ("
    "SELECT p.id, p.parent, p.kind FROM events e JOIN spans p ON e.span = p.id "
    "WHERE e.kind='kernel.lsm.file_denied' AND p.kind='proc' AND p.name LIKE '%python3' "
    "UNION ALL SELECT s.id, s.parent, s.kind FROM spans s JOIN up ON s.id = up.parent) "
    "SELECT COUNT(*) FROM up WHERE kind='tool'") >= 1))
ok.append(("步骤下 Agent 自己的 cat 被 LSM 拒绝", q("SELECT COUNT(*) FROM events e JOIN spans p ON e.span = p.id JOIN spans s ON p.parent = s.id WHERE e.kind='kernel.lsm.file_denied' AND p.kind='proc' AND p.name LIKE '%cat' AND s.kind='step'") >= 1))
audit = [json.loads(l) for l in open(sys.argv[2], encoding="utf-8")]
ok.append(("两次拒绝都进了审计日志", sum(e["kind"] == "kernel.lsm.file_denied" for e in audit) >= 2))
ok.append(("审计里工具进程的拒绝带调用号", any(e["kind"] == "kernel.lsm.file_denied" and "call" in e.get("data", {}) for e in audit)))
print()
for name, good in ok:
    print("  [%s] %s" % ("通过" if good else "失败", name))
sys.exit(0 if all(g for _, g in ok) else 1)
PY
echo "== 通过：两次越权读都被 eBPF LSM 拒绝、写进审计日志，任务树按 任务 → Agent → 步骤 → 工具调用 → 进程 存进 SQLite"
