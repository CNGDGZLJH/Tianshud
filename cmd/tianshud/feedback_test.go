package main

import (
	"os"
	"path/filepath"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/sched"
)

// recordEnforcer 记录 SetClass 调用，供测试断言降级动作。
type recordEnforcer struct {
	calls map[string]sched.Class
}

func (r *recordEnforcer) SetClass(path string, c sched.Class) error {
	if r.calls == nil {
		r.calls = map[string]sched.Class{}
	}
	r.calls[path] = c
	return nil
}
func (r *recordEnforcer) Forget(string) error { return nil }
func (r *recordEnforcer) Name() string        { return "record" }

func TestPickAgents(t *testing.T) {
	agents := []*acb.ACB{
		{ID: "a-1", State: acb.Ready, Priority: 50},
		{ID: "a-2", State: acb.Waiting, Priority: 10},
		{ID: "a-3", State: acb.Suspended, Priority: 90},
		{ID: "a-4", State: acb.Suspended, Priority: 30},
		{ID: "a-5", State: acb.Exited, Priority: 0},
	}
	// 最低优先级可挂起：a-2（10，WAITING 可挂起）
	if id := lowestPriorityActive(agents); id != "a-2" {
		t.Fatalf("lowestPriorityActive = %q, want a-2", id)
	}
	// 最高优先级被挂起：a-3（90）
	if id := highestPrioritySuspended(agents); id != "a-3" {
		t.Fatalf("highestPrioritySuspended = %q, want a-3", id)
	}
}

func writePressure(t *testing.T, avg10 string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "memory.pressure")
	content := "some avg10=" + avg10 + " avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFeedbackDemoteAndSuspend(t *testing.T) {
	agents := []*acb.ACB{
		{ID: "a-1", State: acb.Waiting, Priority: 10, CgroupPath: "/cg/a-1"},
		{ID: "a-2", State: acb.Ready, Priority: 5, CgroupPath: "/cg/a-2"},
	}
	var suspended []string
	rec := &recordEnforcer{}
	f := feedback{
		list:         func() []*acb.ACB { return agents },
		suspend:      func(id string) error { suspended = append(suspended, id); return nil },
		resume:       func(string) error { return nil },
		enforcer:     rec,
		gate:         sched.NewPressureGate(),
		pressurePath: writePressure(t, "35.0"), // >30 → 挂起档
	}
	f.step()
	// WAITING 的 a-1 被降到后台
	if rec.calls["/cg/a-1"] != sched.Background {
		t.Fatalf("a-1 应降后台，实际 %v", rec.calls)
	}
	// 最低优先级 a-2（5）被挂起
	if len(suspended) != 1 || suspended[0] != "a-2" {
		t.Fatalf("应挂起 a-2，实际 %v", suspended)
	}
}

func TestFeedbackResumeOnRecover(t *testing.T) {
	agents := []*acb.ACB{
		{ID: "a-1", State: acb.Suspended, Priority: 10},
		{ID: "a-2", State: acb.Suspended, Priority: 90},
	}
	var resumed []string
	gate := sched.NewPressureGate()
	gate.Update(35) // 先进挂起档
	f := feedback{
		list:         func() []*acb.ACB { return agents },
		suspend:      func(string) error { return nil },
		resume:       func(id string) error { resumed = append(resumed, id); return nil },
		enforcer:     &recordEnforcer{},
		gate:         gate,
		frozen:       map[string]bool{"a-2": true},
		pressurePath: writePressure(t, "1.0"), // <5 → 正常档
	}
	f.step()
	// 最高优先级 a-2 先恢复
	if len(resumed) != 1 || resumed[0] != "a-2" {
		t.Fatalf("应恢复 a-2，实际 %v", resumed)
	}
	f.step()
	if len(resumed) != 1 {
		t.Fatal("意外恢复手动挂起的 Agent")
	}
}

func TestFeedbackNoPressureFile(t *testing.T) {
	called := false
	f := feedback{
		list:         func() []*acb.ACB { called = true; return nil },
		gate:         sched.NewPressureGate(),
		pressurePath: "/nonexistent/memory.pressure",
	}
	f.step() // 读不到压力应直接返回，不触发动作
	if called {
		t.Fatal("无压力文件时不应执行动作")
	}
}

func TestWakeRestoresQuotaWeight(t *testing.T) {
	a := &acb.ACB{ID: "a-1", CgroupPath: "/cg/a-1", State: acb.Waiting, Quota: acb.Quota{CPUWeight: 731}}
	got := 0
	f := feedback{list: func() []*acb.ACB { return []*acb.ACB{a} }, gate: sched.NewPressureGate(), enforcer: &recordEnforcer{}, pressurePath: writePressure(t, "20"), restoreWeight: func(_ string, w int) error { got = w; return nil }}
	f.step()
	a.State = acb.Ready
	f.step()
	if got != 731 {
		t.Fatalf("权重=%d", got)
	}
}
