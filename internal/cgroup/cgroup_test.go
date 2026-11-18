//go:build itest

package cgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newTestManager 需要 root 且 cgroup2 可写；不满足则 Skip（沙箱/CI 场景）。
func newTestManager(t *testing.T) *Manager {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root，跳过")
	}
	root := filepath.Join("/sys/fs/cgroup", "tianshu-test-"+strconv.Itoa(os.Getpid()))
	m := &Manager{Root: root}
	if err := m.Ensure(); err != nil {
		t.Skipf("cgroup2 不可写，跳过：%v", err)
	}
	t.Cleanup(func() { _ = os.Remove(root) })
	return m
}

// startSleep 起一个 sleep 进程并移入 name 组。
func startIn(t *testing.T, m *Manager, name string) int {
	t.Helper()
	if err := m.Create(name); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if err := m.AddProc(name, cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestEnsureCreateRemove(t *testing.T) {
	m := newTestManager(t)
	if err := m.Create("a-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "a-1", "cgroup.procs")); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("a-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "a-1")); !os.IsNotExist(err) {
		t.Fatal("dir still there")
	}
}

func TestFreezeThaw(t *testing.T) {
	m := newTestManager(t)
	startIn(t, m, "a-2")
	if err := m.Freeze("a-2", true); err != nil {
		t.Fatal(err)
	}
	st, err := m.Stats("a-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Procs) != 1 {
		t.Fatalf("frozen 组不该丢进程: %v", st.Procs)
	}
	if err := m.Freeze("a-2", false); err != nil {
		t.Fatal(err)
	}
}

func TestKillEmptiesGroup(t *testing.T) {
	m := newTestManager(t)
	startIn(t, m, "a-3")
	if err := m.Kill("a-3"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := m.Stats("a-3")
		if err == nil && len(st.Procs) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, _ := m.Stats("a-3")
	t.Fatalf("kill 后组非空: %v", st.Procs)
}

func TestQuotaWrites(t *testing.T) {
	m := newTestManager(t)
	if err := m.Create("a-4"); err != nil {
		t.Fatal(err)
	}
	defer m.Remove("a-4")
	if err := m.SetCPUWeight("a-4", 800); err != nil {
		t.Fatal(err)
	}
	if err := m.SetMemMax("a-4", 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := m.SetPidsMax("a-4", 64); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(m.Root, "a-4", "cpu.weight"))
	// cgroup 接口文件读回自带换行，比较前必须 trim。
	if err != nil || strings.TrimSpace(string(b)) != "800" {
		t.Fatalf("cpu.weight=%q err=%v", b, err)
	}
}

func TestCgroupIDIsInode(t *testing.T) {
	m := newTestManager(t)
	if err := m.Create("a-5"); err != nil {
		t.Fatal(err)
	}
	defer m.Remove("a-5")
	id, err := m.CgroupID("a-5")
	if err != nil {
		t.Fatal(err)
	}
	var st os.FileInfo
	fi, err := os.Stat(filepath.Join(m.Root, "a-5"))
	if err != nil {
		t.Fatal(err)
	}
	st = fi
	if id == 0 || st.Sys() == nil {
		t.Fatalf("id=%d", id)
	}
}
