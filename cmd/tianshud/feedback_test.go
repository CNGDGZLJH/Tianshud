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

// forgetEnforcer 记录 SetClass/Forget 调用顺序。
type forgetEnforcer struct {
	set    []string
	forgot []string
}

func (f *forgetEnforcer) SetClass(path string, _ sched.Class) error {
	f.set = append(f.set, path)
	return nil
}
func (f *forgetEnforcer) Forget(path string) error {
	f.forgot = append(f.forgot, path)
	return nil
}
func (f *forgetEnforcer) Name() string { return "forget" }

// forgetIDEnforcer 模拟 sched_ext 实现：目录删了也能按 inode 删。
type forgetIDEnforcer struct {
	forgetEnforcer
	ids []uint64
}

func (f *forgetIDEnforcer) ForgetID(id uint64) error {
	f.ids = append(f.ids, id)
	return nil
}

func TestClassForWeight(t *testing.T) {
	cases := []struct {
		w    int
		want sched.Class
	}{
		{800, sched.Critical},
		{500, sched.Critical},
		{100, sched.Normal},
		{51, sched.Normal},
		{50, sched.Background},
		{10, sched.Background},
		{0, sched.Normal}, // 没配额按普通，避免误进后台被饿
	}
	for _, tc := range cases {
		if got := classForWeight(tc.w); got != tc.want {
			t.Fatalf("classForWeight(%d) = %d, want %d", tc.w, got, tc.want)
		}
	}
}

func TestSyncClassesAssignsOnceAndForgets(t *testing.T) {
	enf := &forgetEnforcer{}
	agents := []*acb.ACB{
		{ID: "a-1", State: acb.Ready, CgroupPath: "/cg/a-1", Quota: acb.Quota{CPUWeight: 800}},
		{ID: "a-2", State: acb.Thinking, CgroupPath: "/cg/a-2", Quota: acb.Quota{CPUWeight: 100}},
		{ID: "a-3", State: acb.Waiting, CgroupPath: "/cg/a-3", Quota: acb.Quota{CPUWeight: 10}},
	}
	f := &feedback{list: func() []*acb.ACB { return agents }, enforcer: enf}
	f.syncClasses()
	if len(enf.set) != 3 {
		t.Fatalf("首次应为三个 Agent 各写一次，实际 %v", enf.set)
	}

	// 第二轮不应重复写（PSI 降级后不能被改回去）。
	f.syncClasses()
	if len(enf.set) != 3 {
		t.Fatalf("第二轮不该重复写，实际 %v", enf.set)
	}

	// a-2 退出后应摘掉表项。
	agents[1].State = acb.Exited
	f.syncClasses()
	if len(enf.forgot) != 1 || enf.forgot[0] != "/cg/a-2" {
		t.Fatalf("应摘掉 /cg/a-2，实际 %v", enf.forgot)
	}
	if _, ok := f.classes["a-2"]; ok {
		t.Fatal("a-2 的记录应删除")
	}
}

// Agent 退出后 lifecycle 会删掉 cgroup 目录，这时只剩 inode 可用；
// 必须按 inode 摘表项，否则表里会留下死条目直到下次重启。
func TestSyncClassesForgetsByInodeWithoutDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a-1")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := sched.CgroupID(dir)
	if err != nil {
		t.Fatal(err)
	}

	enf := &forgetIDEnforcer{}
	agents := []*acb.ACB{
		{ID: "a-1", State: acb.Ready, CgroupPath: dir, Quota: acb.Quota{CPUWeight: 800}},
	}
	f := &feedback{list: func() []*acb.ACB { return agents }, enforcer: enf}
	f.syncClasses()
	if f.classes["a-1"].ino != want {
		t.Fatalf("应记下 inode %d，实际 %d", want, f.classes["a-1"].ino)
	}

	// 目录被删掉后退出，只能按 inode 摘。
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	agents[0].State = acb.Exited
	f.syncClasses()
	if len(enf.ids) != 1 || enf.ids[0] != want {
		t.Fatalf("应按 inode %d 删表项，实际 %v", want, enf.ids)
	}
	if len(enf.forgot) != 0 {
		t.Fatalf("不该再退回按路径删，实际 %v", enf.forgot)
	}
}
