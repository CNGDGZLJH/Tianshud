//go:build itest

package main

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// TestInflightMessageSurvivesCrash：场景一的缺陷（12-16）。Agent 取走一条消息后、
// 处理完之前崩溃，监督者重启它；新一代第一次收信应拿到同一条消息，而不是等到超时。
func TestInflightMessageSurvivesCrash(t *testing.T) {
	d := startM2Daemon(t)
	prog, err := filepath.Abs("testdata/inflight/agent.py")
	if err != nil {
		t.Fatal(err)
	}
	id := d.spawn("coder", []string{"python3", prog})
	code, sent := d.do("POST", "/v1/bus/send", map[string]any{
		"to": id, "kind": "request", "text": "请修复 issue-1",
	})
	if code != http.StatusOK {
		t.Fatalf("发消息：%d %v", code, sent)
	}
	got := readJSONFile(t, waitFile(t, filepath.Join(d.dir, "inflight-got.json"), 30*time.Second))
	if str(got, "text") != "请修复 issue-1" || str(got, "id") == "" {
		t.Fatalf("重启后收到的不是原来那条：发 %v，收 %v", sent, got)
	}
	if num(got, "restarts") < 1 {
		t.Fatalf("应是重启后的那一代收到：%v", got)
	}
	d.waitAgent(id, 10*time.Second, func(a map[string]any) bool {
		return str(a, "state") == "EXITED" && str(a, "exit_reason") == "done"
	})
}
