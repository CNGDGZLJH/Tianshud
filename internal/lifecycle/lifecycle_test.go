//go:build itest

package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/cgroup"
	"tianshu/internal/store"
)

// 本文件是 M1 验收 1/2/3/5 的单元层证据。需要 root + cgroup2 可写
// （附录 A 约定：非 root 环境 t.Skip，真机 CI 上跑）。
func newTestManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root：cgroup 写权限")
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := filepath.Join("/sys/fs/cgroup", fmt.Sprintf("tianshu-test-%d", os.Getpid()))
	cg := &cgroup.Manager{Root: root}
	if err := cg.Ensure(); err != nil {
		t.Skipf("cgroup2 不可写：%v", err)
	}
	t.Cleanup(func() { _ = os.Remove(root) })
	m := NewManager(st, cg)
	t.Cleanup(func() {
		for _, a := range m.List() {
			if a.State != acb.Exited {
				_ = m.Kill(a.ID, "cleanup")
			}
		}
		time.Sleep(200 * time.Millisecond)
		_ = os.RemoveAll(root)
	})
	return m, st
}

func waitState(t *testing.T, m *Manager, id string, target acb.State, d time.Duration) *acb.ACB {
	t.Helper()
	a, err := m.Wait(id, &target, d)
	if err != nil {
		t.Fatalf("wait %s -> %s: %v", id, target, err)
	}
	return a
}

// 验收 1：spawn 后状态 READY，进程在其专属 cgroup 内。
func TestSpawnReadyAndInCgroup(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.State != acb.Ready {
		t.Fatalf("state = %s, want READY", a.State)
	}
	cg := &cgroup.Manager{Root: filepath.Dir(a.CgroupPath)}
	st, err := cg.Stats(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range st.Procs {
		if p == a.PID {
			found = true
		}
	}
	if !found {
		t.Fatalf("procs %v 不含 pid %d", st.Procs, a.PID)
	}
}

// 表 3.2：exit 0 → EXITED(done)。
func TestCleanExit(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "0.2"}})
	if err != nil {
		t.Fatal(err)
	}
	got := waitState(t, m, a.ID, acb.Exited, 5*time.Second)
	if got.ExitReason != "done" || got.ExitCode != 0 {
		t.Fatalf("exit=%d reason=%q, want 0/done", got.ExitCode, got.ExitReason)
	}
}

// 表 3.2：非零退出 → FAILED(crash)。
func TestCrashExit(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sh", "-c", "exit 3"}})
	if err != nil {
		t.Fatal(err)
	}
	got := waitState(t, m, a.ID, acb.Failed, 5*time.Second)
	if got.ExitReason != "crash" || got.ExitCode != 3 {
		t.Fatalf("exit=%d reason=%q, want 3/crash", got.ExitCode, got.ExitReason)
	}
}

// 验收 2：suspend → frozen 且状态 SUSPENDED；resume → READY。
func TestSuspendResume(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Suspend(a.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(a.ID)
	if got.State != acb.Suspended {
		t.Fatalf("state = %s, want SUSPENDED", got.State)
	}
	cg := &cgroup.Manager{Root: filepath.Dir(a.CgroupPath)}
	if b, err := os.ReadFile(filepath.Join(cg.Root, a.ID, "cgroup.freeze")); err != nil {
		t.Fatal(err)
	} else if trim := string(b[:1]); trim != "1" {
		t.Fatalf("cgroup.freeze = %q, want 1", string(b))
	}
	if err := m.Resume(a.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = m.Get(a.ID)
	if got.State != acb.Ready {
		t.Fatalf("after resume state = %s, want READY", got.State)
	}
}

// 验收 3：Kill 杀掉 Agent fork 出来的全部子孙进程。
func TestKillReapsWholeTree(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker",
		Cmd: []string{"sh", "-c", "sleep 40 & sleep 40 & wait"}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // 等两个子 sleep 落地
	if err := m.Kill(a.ID, "killed"); err != nil {
		t.Fatal(err)
	}
	waitState(t, m, a.ID, acb.Exited, 5*time.Second)
	cg := &cgroup.Manager{Root: filepath.Dir(a.CgroupPath)}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := cg.Stats(a.ID)
		if err == nil && len(st.Procs) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _ := cg.Stats(a.ID)
	t.Fatalf("kill 后 cgroup 仍有进程：%v", st.Procs)
}

// 验收 5（单元层）：Recover 从 store + cgroup.procs 收养存活 Agent。
func TestRecoverAdopts(t *testing.T) {
	m, st := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "60"}})
	if err != nil {
		t.Fatal(err)
	}
	// 模拟 tianshud 重启：新 Manager 用同一 store/cgroup 树
	m2 := NewManager(st, &cgroup.Manager{Root: filepath.Dir(a.CgroupPath)})
	if err := m2.Recover(); err != nil {
		t.Fatal(err)
	}
	got, err := m2.Get(a.ID)
	if err != nil {
		t.Fatalf("recover 后查不到 %s: %v", a.ID, err)
	}
	if got.PID != a.PID || got.State == acb.Exited || got.State == acb.Failed {
		t.Fatalf("收养结果异常：pid=%d state=%s", got.PID, got.State)
	}
	_ = m.Kill(a.ID, "cleanup")
}

func TestTaskProgramWorkdirInheritance(t *testing.T) {
	m, _ := newTestManager(t)
	dir := t.TempDir()
	parent, err := m.Spawn(SpawnRequest{Role: "planner", TaskID: "t-demo", Workdir: dir, Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	child, err := m.Spawn(SpawnRequest{Role: "coder", Parent: parent.ID, Cmd: []string{"sh", "-c", `printf '%s' "$TIANSHU_AGENT_ID" > observed`}})
	if err != nil {
		t.Fatal(err)
	}
	a := waitState(t, m, child.ID, acb.Exited, 3*time.Second)
	data, err := os.ReadFile(filepath.Join(dir, "observed"))
	if err != nil || string(data) != child.ID || a.TaskID != "t-demo" || a.Workdir != dir {
		t.Fatalf("child=%+v observed=%q err=%v", a, data, err)
	}
}

// 3.4 节：Spawn 显式注入 TIANSHU_SOCK，Agent 不必依赖 daemon 的环境继承。
func TestSpawnInjectsSocketEnv(t *testing.T) {
	m, _ := newTestManager(t)
	sock := filepath.Join(t.TempDir(), "tianshud.sock")
	m.SetSocket(sock)
	dir := t.TempDir()
	a, err := m.Spawn(SpawnRequest{Role: "worker", Workdir: dir,
		Cmd: []string{"sh", "-c", `printf '%s|%s' "$TIANSHU_AGENT_ID" "$TIANSHU_SOCK" > env.txt`}})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, a.ID, acb.Exited, 3*time.Second)
	data, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if want := a.ID + "|" + sock; string(data) != want {
		t.Fatalf("子进程环境 = %q，期望 %q", data, want)
	}
}

// 外部 freeze（chaos hang）必须被采样发现并转 FAILED(hang)，交给监督者重启。
func TestUpdateUsageDetectsExternalHang(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	// 不经过 Manager.Suspend，直接冻结，模拟 tsctl chaos hang。
	if err := m.cg.Freeze(a.ID, true); err != nil {
		t.Fatal(err)
	}
	m.UpdateUsage(a.ID)
	failed := acb.Failed
	got := waitState(t, m, a.ID, failed, 2*time.Second)
	if got.ExitReason != "hang" {
		t.Fatalf("挂死原因 = %q，期望 hang", got.ExitReason)
	}
	// 重复采样不应把已经 FAILED 的记录再动一次。
	m.UpdateUsage(a.ID)
	if again, _ := m.Get(a.ID); again.State != acb.Failed {
		t.Fatalf("重复采样后状态 = %s", again.State)
	}
}

// 正常 Suspend 走的是 freeze→Transit(SUSPENDED)，采样协程不能误判成 hang。
func TestSuspendIsNotMistakenForHang(t *testing.T) {
	m, _ := newTestManager(t)
	a, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Suspend(a.ID); err != nil {
		t.Fatal(err)
	}
	m.UpdateUsage(a.ID)
	got, err := m.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != acb.Suspended {
		t.Fatalf("挂起后的状态 = %s，期望 SUSPENDED", got.State)
	}
	if err := m.Resume(a.ID); err != nil {
		t.Fatalf("resume: %v", err)
	}
}
