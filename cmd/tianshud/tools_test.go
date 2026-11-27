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
		if _, closeTools, err := openTools(cfg, st, values); err == nil {
			closeTools()
			t.Fatalf("应当拒绝分配 %v", values)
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
	tools, closeTools, err := openTools(cfg, st, []string{"a-1:src/demo=" + host})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	s := api.NewServerWithDeps(nil, nil, st, nil)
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
import os, sys
from tianshu.client import Agent, Client, TianshuError
os.setgroups([])
os.setgid(65534)
os.setuid(65534)
agent = Agent(Client(sys.argv[1], "a-1"), "a-1")
print(agent.tool("read_file", path="src/demo")["handle"])
try:
    agent.tool("git_push")
except TianshuError as err:
    assert err.status == 403 and "明确禁止" in err.message, err
else:
    raise AssertionError("git_push 应被拒绝")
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
	handle := strings.TrimSpace(string(out))
	seg, ok := tools.Results.Get(handle)
	if !ok || seg.Blob != content || seg.Owner != "a-1" || seg.Kind != ctxmgr.ToolOut {
		t.Fatalf("结果句柄 %q 对应段 %+v", handle, seg)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "tool-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 || bytes.Contains(raw, []byte(content[:12])) || bytes.Contains(raw, []byte(host)) {
		t.Fatalf("不符合预期的审计内容: %s", raw)
	}
	for i, kind := range []string{"tool.call", "policy.deny"} {
		var e obs.Event
		if err := json.Unmarshal(lines[i], &e); err != nil || e.Kind != kind || e.Agent != "a-1" || e.Data["role"] != "coder" {
			t.Fatalf("审计: %s (%v)", lines[i], err)
		}
	}
	t.Logf("普通用户 SDK 经 Unix socket 取得句柄 %s，git_push 返回 403；两条审计均已核对", handle)
}
