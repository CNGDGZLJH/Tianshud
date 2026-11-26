//go:build itest

package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/cgroup"
	"tianshu/internal/lifecycle"
	"tianshu/internal/store"
)

// M1 验收 4：崩溃 Agent 重启 3 次后 EXITED(crash)。需要 root（同 lifecycle_test）。
func newSup(t *testing.T) (*lifecycle.Manager, *Supervisor, string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root：cgroup 写权限")
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := filepath.Join("/sys/fs/cgroup", fmt.Sprintf("tianshu-sup-%d", os.Getpid()))
	cg := &cgroup.Manager{Root: root}
	if err := cg.Ensure(); err != nil {
		t.Skipf("cgroup2 不可写：%v", err)
	}
	lc := lifecycle.NewManager(st, cg)
	sup := New(lc, st, 3, time.Hour) // 窗口放大：只考终身 Restarts 上限
	sup.SetQuiet(true)
	t.Cleanup(func() {
		for _, a := range lc.List() {
			if a.State != acb.Exited {
				_ = lc.Kill(a.ID, "cleanup")
			}
		}
		time.Sleep(200 * time.Millisecond)
		_ = os.RemoveAll(root)
	})
	return lc, sup, root
}

func TestEscalateAfterMaxRestarts(t *testing.T) {
	lc, _, _ := newSup(t)
	// false：立即以 1 退出 → FAILED(crash) → supervisor 重启 → 再崩……
	a, err := lc.Spawn(lifecycle.SpawnRequest{Role: "flaky", Cmd: []string{"false"}})
	if err != nil {
		t.Fatal(err)
	}
	target := acb.Exited
	got, err := lc.Wait(a.ID, &target, 10*time.Second)
	if err != nil {
		t.Fatalf("等待 escalate：%v（当前 %+v）", err, lastState(lc, a.ID))
	}
	if got.ExitReason != "crash" {
		t.Fatalf("exit reason = %q, want crash", got.ExitReason)
	}
	if got.Restarts < 3 {
		t.Fatalf("restarts = %d, want >= 3", got.Restarts)
	}
}

func TestOneForOneRecoversOnce(t *testing.T) {
	lc, _, _ := newSup(t)
	marker := filepath.Join(t.TempDir(), "marker")
	cmd := []string{"sh", "-c",
		fmt.Sprintf(`if [ -f %s ]; then sleep 30; else touch %s; exit 1; fi`, marker, marker)}
	a, err := lc.Spawn(lifecycle.SpawnRequest{Role: "worker", Cmd: cmd})
	if err != nil {
		t.Fatal(err)
	}
	// 第一次崩 → supervisor 重启 → 第二次进入 sleep 30 存活
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got, err := lc.Get(a.ID)
		if err == nil && got.Restarts >= 1 &&
			(got.State == acb.Ready || got.State == acb.Thinking || got.State == acb.Acting) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("未在 8s 内观察到重启后存活：%+v", lastState(lc, a.ID))
}

func lastState(lc *lifecycle.Manager, id string) *acb.ACB {
	a, _ := lc.Get(id)
	return a
}
