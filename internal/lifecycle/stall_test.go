//go:build itest

package lifecycle

import (
	"testing"
	"time"

	"tianshu/internal/acb"
)

// 无进展挂死检测（12-16）：睡死的 Agent 被判 FAILED(hang)；在途请求和在用 CPU 的都不算。
func TestUpdateUsageDetectsStall(t *testing.T) {
	m, _ := newTestManager(t)
	m.SetHangTimeout(time.Second)
	sleeper, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	busy, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sh", "-c", "while :; do :; done"}})
	if err != nil {
		t.Fatal(err)
	}
	calling, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	end := m.BeginRequest(m.cg.Root + "/" + calling.ID) // 模拟一个进行中的长轮询
	defer end()
	if noop := m.BeginRequest("/sys/fs/cgroup/other/x"); noop == nil {
		t.Fatal("不属于 Agent 的调用方也要返回可调用的函数")
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		m.RefreshAll()
		if a, _ := m.Get(sleeper.ID); a.State == acb.Failed {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if a, _ := m.Get(sleeper.ID); a.State != acb.Failed || a.ExitReason != "hang" {
		t.Fatalf("睡死的 Agent 应是 FAILED(hang)：%s %s", a.State, a.ExitReason)
	}
	for _, id := range []string{busy.ID, calling.ID} {
		if a, _ := m.Get(id); a.State == acb.Failed {
			t.Fatalf("%s 不该被判挂死（%s）", id, a.ExitReason)
		}
	}
}

// 关闭时（默认）睡死的 Agent 不动，行为和以前一样。
func TestStallDetectionOffByDefault(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		m.RefreshAll()
		time.Sleep(200 * time.Millisecond)
	}
	if got, _ := m.Get(a.ID); got.State != acb.Ready {
		t.Fatalf("没打开检测时不应改状态：%s", got.State)
	}
}
