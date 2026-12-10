//go:build itest

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tianshu/internal/cgroup"
	"tianshu/internal/lifecycle"
	"tianshu/internal/sched"
	"tianshu/internal/store"
)

// 12 月 10 日场景二复现：常规模式（enforcer=cgroup）下，同一角色先跑一个小
// 任务、再跑一个大任务。角色峰值估计只能进准入额度，后一个任务的 memory.max
// 必须仍是 max，不能被 2×24MiB 的估计卡死。
func TestRoleEstimateDoesNotCapMemory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要 root 写 cgroup")
	}
	root, err := os.MkdirTemp("/sys/fs/cgroup", "tianshu-role-mem-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(root) }()
	cg := &cgroup.Manager{Root: root}
	if err = cg.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	lc := lifecycle.NewManager(st, cg)

	done := make(chan string, 8)
	var sc *sched.Sched
	onStart := taskStarter(lc, func(id, agent string) { sc.SetAgent(id, agent) },
		func(id string, d time.Duration, peak int64) {
			if err := sc.Complete(id, d, peak); err != nil {
				t.Errorf("complete %s: %v", id, err)
			}
			done <- "done:" + id
		},
		func(id string) {
			_ = sc.Fail(id)
			done <- "failed:" + id
		})
	sc = sched.New(sched.Resources{CPU: 8, Mem: 8 << 30}, onStart)
	sc.UseRoleEstimates(nil, st.PutTaskCompletion)

	alloc := func(mb int) []string {
		return []string{"python3", "-c", fmt.Sprintf("x = bytearray(%d * 1024 * 1024)", mb)}
	}
	wait := func(want string) {
		t.Helper()
		select {
		case got := <-done:
			if got != want {
				t.Fatalf("任务结果 = %s，期望 %s", got, want)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("等 %s 超时", want)
		}
	}

	// 第一轮：24 MiB，角色峰值估计落在 24 MiB 附近。
	if err := sc.Submit(&sched.Task{ID: "small", Role: "coder", Program: alloc(24), TimeoutS: 20}); err != nil {
		t.Fatal(err)
	}
	sc.Admit()
	wait("done:small")

	// 第二轮：300 MiB。估计（2×24MiB）不能变成硬上限。
	if err := sc.Submit(&sched.Task{ID: "big", Role: "coder", Program: alloc(300), TimeoutS: 20}); err != nil {
		t.Fatal(err)
	}
	big, _ := sc.Get("big")
	if !big.MemEstimated || big.Demand.Mem == 0 {
		t.Fatalf("未声明内存的任务应打上估计标记：MemEstimated=%v Demand.Mem=%v", big.MemEstimated, big.Demand.Mem)
	}
	sc.Admit()
	agentID := ""
	if a, err := sc.Get("big"); err == nil {
		agentID = a.AgentID
	}
	if agentID == "" {
		t.Fatal("大任务没有分配到 Agent")
	}
	if raw, err := os.ReadFile(filepath.Join(root, agentID, "memory.max")); err != nil || string(raw) != "max\n" {
		t.Fatalf("大任务 memory.max=%q err=%v，估计不该成为硬上限", raw, err)
	}
	wait("done:big")
}
