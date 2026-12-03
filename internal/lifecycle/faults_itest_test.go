//go:build itest

package lifecycle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"tianshu/internal/acb"
	"time"
)

func TestFaultQuotaAndGeneration(t *testing.T) {
	m, _ := newTestManager(t)
	if err := m.cg.Create("a-1"); err != nil {
		t.Fatal(err)
	}
	if err := m.cg.SetMemMax("a-1", 16777216); err != nil {
		t.Fatal(err)
	}
	a, err := m.Spawn(SpawnRequest{Role: "parent", Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(dir, want string) {
		t.Helper()
		b, e := os.ReadFile(filepath.Join(dir, "memory.max"))
		if e != nil || strings.TrimSpace(string(b)) != want {
			t.Fatalf("memory.max=%q want=%s err=%v", b, want, e)
		}
	}
	check(a.CgroupPath, "max")
	b, err := m.Spawn(SpawnRequest{Parent: a.ID, Quota: acb.Quota{MemMax: 67108864}, Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := m.Spawn(SpawnRequest{Parent: b.ID, Cmd: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	check(c.CgroupPath, "67108864")
	if err = m.Kill(c.ID, "timeout"); err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, m, c.ID, acb.Exited, 5*time.Second); got.ExitReason != "timeout" {
		t.Fatal(got.ExitReason)
	}
	pids, err := m.cg.Procs(c.ID)
	if err != nil || len(pids) != 0 {
		t.Fatalf("pids=%v err=%v", pids, err)
	}
}

func TestFaultOOMThenCrash(t *testing.T) {
	m, _ := newTestManager(t)
	marker := filepath.Join(t.TempDir(), "ran")
	a, err := m.Spawn(SpawnRequest{Quota: acb.Quota{MemMax: 64 << 20}, Cmd: []string{"sh", "-c", `if test -f "$1"; then exit 17; fi; touch "$1"; exec python3 -c 'x=bytearray(128*1024*1024)'`, "sh", marker}})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, m, a.ID, acb.Failed, 15*time.Second); got.ExitReason != "oom" {
		t.Fatal(got.ExitReason)
	}
	if err = m.Restart(a.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, m, a.ID, acb.Failed, 5*time.Second); got.ExitReason != "crash" || got.ExitCode != 17 {
		t.Fatalf("%+v", got)
	}
}
