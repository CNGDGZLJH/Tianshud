//go:build linux && itest

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 通过真实 socket 验证启动、任务执行、持久化恢复和受控退出。
func TestDaemonSocketRoundTrip(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要 root 创建测试 cgroup")
	}
	t.Setenv("TIANSHU_SOCK", "")
	root, err := os.MkdirTemp("/sys/fs/cgroup", "tianshu-bench-")
	if err != nil {
		t.Fatal(err)
	}
	// 验证器要求八位后缀，使用独立且稳定的测试名称。
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("tianshu-bench-%08x", os.Getpid())
	root = filepath.Join("/sys/fs/cgroup", name)
	t.Cleanup(func() {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if e.IsDir() {
				p := filepath.Join(root, e.Name())
				_ = os.WriteFile(filepath.Join(p, "cgroup.kill"), []byte("1"), 0600)
				if err := os.Remove(p); err != nil {
					t.Error(err)
				}
			}
		}
		if err := os.Remove(root); err != nil {
			t.Error(err)
		}
	})
	dir, err := os.MkdirTemp("", "ts-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	sock := filepath.Join(dir, "d.sock")
	policies, err := filepath.Abs("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"socket": sock, "data_dir": filepath.Join(dir, "data"), "policies_dir": policies, "enforcer": "cgroup", "experiment": map[string]any{"cgroup": name, "order": "fifo", "admission": true, "memory_mib": 128}, "gateway": map[string]any{"default": "mock", "backends": []any{map[string]any{"name": "mock", "base_url": "http://127.0.0.1:1/v1", "model": "mock"}}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	for round := 0; round < 2; round++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- runContext(ctx, path, nil) }()
		stop := func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("daemon 未退出")
			}
		}
		func() {
			defer stop()
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				resp, err := client.Get("http://unix/v1/tasks")
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("就绪检查 HTTP 状态=%d", resp.StatusCode)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal(err)
				}
			}
			if round == 0 {
				resp, err := client.Post("http://unix/v1/tasks", "application/json", bytes.NewBufferString(`{"id":"socket-task","role":"demo","program":["sleep","0.1"],"demand":{"cpu":1}}`))
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != 201 {
					t.Fatalf("提交状态=%d", resp.StatusCode)
				}
			}
			for deadline := time.Now().Add(6 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				resp, err := client.Get("http://unix/v1/tasks/socket-task")
				if err != nil {
					t.Fatal(err)
				}
				var task struct {
					State   string
					AgentID string `json:"agent_id"`
				}
				err = json.NewDecoder(resp.Body).Decode(&task)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if task.State == "DONE" && task.AgentID != "" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("任务未完成: %+v", task)
				}
			}
		}()
	}
}
