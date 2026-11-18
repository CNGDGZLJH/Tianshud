package sched

import "testing"

// 编译期检查：NoopEnforcer 实现了 Enforcer。新增实现时照样加一行。
var _ Enforcer = NoopEnforcer{}

func TestNoopEnforcer(t *testing.T) {
	var e Enforcer = NoopEnforcer{}
	if err := e.SetClass("/sys/fs/cgroup/tianshu/a-1", Critical); err != nil {
		t.Fatal(err)
	}
	if err := e.Forget("/sys/fs/cgroup/tianshu/a-1"); err != nil {
		t.Fatal(err)
	}
	if e.Name() != "noop" {
		t.Fatalf("Name() = %q", e.Name())
	}
}
