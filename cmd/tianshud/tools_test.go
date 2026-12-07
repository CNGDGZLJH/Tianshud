package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/api"
	"tianshu/internal/config"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/store"
)

func TestToolAssignments(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	cfg := &config.Config{DataDir: t.TempDir(), PoliciesDir: "../../policies"}
	if err := st.PutACB(&acb.ACB{ID: "a-1", State: acb.Ready}); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(cfg.DataDir, "input")
	if err := os.WriteFile(host, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	assignment := "a-1:src/input=" + host
	for _, values := range [][]string{{"incomplete"}, {"a-2:src/input=" + host}, {assignment, assignment}, {"a-1:src/input=" + cfg.DataDir}} {
		if _, closeTools, err := openTools(cfg, st, values, nil); err == nil {
			closeTools()
			t.Fatalf("应当拒绝分配 %v", values)
		}
	}
}

func TestScenarioReadTools(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	cfg := &config.Config{DataDir: t.TempDir(), PoliciesDir: "../../policies"}
	if err := st.PutACB(&acb.ACB{ID: "a", State: acb.Ready}); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(cfg.DataDir, "source")
	if err := os.WriteFile(host, []byte("one\ndef f():\n"), 0600); err != nil {
		t.Fatal(err)
	}
	service, closeTools, err := openTools(cfg, st, []string{"a:src/lib.py=" + host, "a:.env=" + host, "a:.ssh/key.py=" + host}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	run := service.Executor.RunTool
	ctx := context.Background()
	list, err := run(ctx, "a", "planner", "list_dir", nil)
	if err != nil || string(list.Stdout) != "src/\n" {
		t.Fatalf("目录结果 %q, %v", list.Stdout, err)
	}
	// 运行时派生、没有 -tool-input 分配的 Agent 从 ACB 里的任务工作目录读（#8）。
	work := filepath.Join(cfg.DataDir, "work")
	if err := os.MkdirAll(filepath.Join(work, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "src", "w.py"), []byte("def g():\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.PutACB(&acb.ACB{ID: "w", State: acb.Ready, Workdir: work}); err != nil {
		t.Fatal(err)
	}
	if list, err := run(ctx, "w", "planner", "list_dir", map[string]any{"path": "src"}); err != nil || string(list.Stdout) != "w.py\n" {
		t.Fatalf("工作目录的目录结果 %q, %v", list.Stdout, err)
	}
	for _, tc := range []struct {
		agent, role, tool string
		args              map[string]any
	}{
		{"other", "planner", "list_dir", nil}, {"a", "reviewer", "list_dir", nil},
		{"w", "planner", "read_file", map[string]any{"path": "../source"}},
		{"w", "planner", "read_file", map[string]any{"path": "src/none.py"}},
		{"a", "planner", "grep", map[string]any{"pattern": "f", "path": "../"}},
		{"a", "tester", "git_push", nil}, {"a", "planner", "bash", nil},
	} {
		if _, err := run(ctx, tc.agent, tc.role, tc.tool, tc.args); err == nil {
			t.Fatalf("意外放行 %+v", tc)
		}
	}
	if os.Getenv("TIANSHU_TEST_BWRAP") == "1" {
		res, err := run(ctx, "a", "planner", "grep", map[string]any{"pattern": "def f"})
		if err != nil || string(res.Stdout) != "src/lib.py:2:def f():\n" {
			t.Fatalf("搜索结果 %q, %v", res.Stdout, err)
		}
		res, err = run(ctx, "w", "planner", "read_file", map[string]any{"path": "src/w.py"})
		if err != nil || string(res.Stdout) != "def g():\n" {
			t.Fatalf("工作目录读取结果 %q, %v", res.Stdout, err)
		}
	}
}

// 用例仅在独立的临时 cgroup 里启动客户端，不改宿主控制器或已有 Agent。
func TestSDKToolUnixRoundTrip(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("需要 root 和 TIANSHU_TEST_BWRAP=1 以创建测试 cgroup 并运行真实 L1")
	}
	root, err := os.MkdirTemp("/sys/fs/cgroup", "ts-tool-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(root); err != nil {
			t.Error(err)
		}
	})
	group := filepath.Join(root, "tianshu", "a-1")
	if err := os.MkdirAll(group, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, dir := range []string{group, filepath.Dir(group)} {
			if err := os.Remove(dir); err != nil {
				t.Error(err)
			}
		}
	})
	cg, err := os.Open(group)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cg.Close() }()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.PutACB(&acb.ACB{ID: "a-1", Role: "coder", State: acb.Ready, CgroupPath: group}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{PoliciesDir: "../../policies", DataDir: t.TempDir()}
	const content = "仅分配给本次验收的输入\n"
	host := filepath.Join(cfg.DataDir, "input")
	if err := os.WriteFile(host, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s := api.NewServerWithDeps(nil, nil, st, nil)
	s.Events = obs.NewHub()
	tools, closeTools, err := openTools(cfg, st, []string{"a-1:src/demo=" + host}, s.Events)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	s.Tools = tools

	sockDir, err := os.MkdirTemp("", "ts-tool-sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(sockDir) }()
	if err := os.Chmod(sockDir, 0o711); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(sockDir, "s")
	l, err := api.NewListener(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err := os.Chown(socket, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- api.Serve(l, s.Handler()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-B", "-c", `
import json, os, sys
from tianshu.client import Agent, Client, TianshuError, _UnixHTTPConnection
os.setgroups([])
os.setgid(65534)
os.setuid(65534)
agent = Agent(Client(sys.argv[1], "a-1"), "a-1")
stream = _UnixHTTPConnection(sys.argv[1], timeout=5)
stream.request("GET", "/v1/events", headers={"X-Agent-Id": "a-1"})
response = stream.getresponse()
assert response.status == 200 and response.getheader("Content-Type") == "text/event-stream"
print(agent.tool("read_file", path="src/demo")["handle"])
for name, args, status, reason in (
    ("git_push", {}, 403, "明确禁止"),
    ("bash", {"cmd": "true"}, 503, "未就绪"),
):
    try:
        agent.tool(name, **args)
    except TianshuError as err:
        assert err.status == status and reason in err.message, err
    else:
        raise AssertionError(f"{name} 应返回 {status}")
for kind in ("tool.call", "policy.deny", "tool.call"):
    event_id = response.readline().decode().strip()
    data = response.readline().decode()
    assert data.startswith("data: ") and response.readline() == b"\n"
    event = json.loads(data[6:])
    assert event_id == f"id: {event['seq']}" and event["kind"] == kind
    print(data[6:].strip())
stream.close()
`, socket)
	cmd.Env = append(os.Environ(), "PYTHONPATH=../../sdk/python")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cg.Fd())}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("SDK: %v\n%s", err, out)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("结束监听: %v", err)
	}
	output := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(output) != 4 {
		t.Fatalf("应收到一个句柄和三个事件: %s", out)
	}
	handle := output[0]
	seg, ok := tools.Results.Get(handle)
	if !ok || seg.Blob != content || seg.Owner != "a-1" || seg.Kind != ctxmgr.ToolOut {
		t.Fatalf("结果句柄 %q 对应段 %+v", handle, seg)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "tool-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 3 || bytes.Contains(raw, []byte(content[:12])) || bytes.Contains(raw, []byte(host)) {
		t.Fatalf("不符合预期的审计内容: %s", raw)
	}
	for i, want := range []struct{ kind, tool, outcome string }{
		{"tool.call", "read_file", "ok"}, {"policy.deny", "git_push", "denied"}, {"tool.call", "bash", "unavailable"},
	} {
		var e obs.Event
		if err := json.Unmarshal(lines[i], &e); err != nil || e.Kind != want.kind || e.Agent != "a-1" ||
			e.Data["role"] != "coder" || e.Data["tool"] != want.tool || e.Data["outcome"] != want.outcome {
			t.Fatalf("审计: %s (%v)", lines[i], err)
		}
		var live obs.Event
		if err := json.Unmarshal([]byte(output[i+1]), &live); err != nil || live.Seq != uint64(i+1) || !reflect.DeepEqual(e, live) {
			t.Fatalf("实时事件与审计记录不一致: %s / %s (%v)", output[i+1], lines[i], err)
		}
	}
	t.Logf("普通用户 SDK 读取成功（句柄 %s），git_push 返回 403，缺少 L3 时 bash 返回 503。三条 SSE 事件与磁盘审计逐条一致", handle)
}
