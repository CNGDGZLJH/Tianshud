//go:build itest

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"tianshu/internal/acb"
	"tianshu/internal/cgroup"
	"tianshu/internal/lifecycle"
	"tianshu/internal/sched"
	"tianshu/internal/store"
	"time"
)

func TestTaskTimeoutReapsAgent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要 root 写 cgroup")
	}
	root, err := os.MkdirTemp("/sys/fs/cgroup", "tianshu-watchdog-")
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
	id := ""
	result := make(chan string, 1)
	start := taskStarter(lc, func(_, a string) { id = a }, func(string, time.Duration, int64) { result <- "done" }, func(string) { result <- "failed" })
	start(&sched.Task{ID: "hang", Program: []string{"sleep", "60"}, Demand: sched.Resources{Mem: 64 << 20}, TimeoutS: 1})
	if id == "" {
		t.Fatal("未创建任务 Agent")
	}
	defer func() { _ = cg.Remove(id) }()
	raw, err := os.ReadFile(filepath.Join(root, id, "memory.max"))
	if err != nil || string(raw) != fmt.Sprintln(64<<20) {
		t.Fatalf("memory.max=%q err=%v", raw, err)
	}
	select {
	case state := <-result:
		if state != "failed" {
			t.Fatal(state)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("超时未回收")
	}
	a, err := lc.Get(id)
	if err != nil || a.State != acb.Exited || a.ExitReason != "timeout" {
		t.Fatalf("%+v %v", a, err)
	}
	pids, err := cg.Procs(id)
	if err != nil || len(pids) != 0 {
		t.Fatalf("pids=%v err=%v", pids, err)
	}
}
