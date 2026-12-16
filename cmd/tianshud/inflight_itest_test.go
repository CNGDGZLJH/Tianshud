//go:build itest

package main

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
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

// TestStalledAgentIsRestarted：进程活着、没被冻结，只是睡死不动（E4 的 hang 故障就是这样），
// 打开 hang_timeout_s 后应被判 FAILED(hang) 并由监督者重启（12-16 补）。
func TestStalledAgentIsRestarted(t *testing.T) {
	d := startM2DaemonWith(t, map[string]any{"hang_timeout_s": 2})
	prog, err := filepath.Abs("testdata/inflight/stall.py")
	if err != nil {
		t.Fatal(err)
	}
	id := d.spawn("coder", []string{"python3", prog})
	// 另一个 Agent 一直在长轮询收信：请求进行中，不能被误判。
	waiter, err := filepath.Abs("testdata/inflight/waiter.py")
	if err != nil {
		t.Fatal(err)
	}
	wid := d.spawn("coder", []string{"python3", waiter})
	got := readJSONFile(t, waitFile(t, filepath.Join(d.dir, "stall-done.json"), 30*time.Second))
	if num(got, "restarts") < 1 {
		t.Fatalf("应是重启后的那一代写出结果：%v", got)
	}
	// 迁移记录接口返回数组，d.do 按对象解码会是空的，这里直接读原文。
	resp, err := d.client.Get("http://unix/v1/agents/" + id + "/transitions")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "hang") {
		t.Fatalf("迁移记录里应有 hang：%d %s", resp.StatusCode, raw)
	}
	w := d.agent(wid)
	if num(w, "restarts") != 0 || str(w, "state") == "FAILED" {
		t.Fatalf("在长轮询收信的 Agent 被误判挂死：%v", w)
	}
}
