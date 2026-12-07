package supervisor

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/cgroup"
	"tianshu/internal/lifecycle"
	"tianshu/internal/store"
)

// 使用持久化 ACB 验证兄弟选择、检查点和升级，不启动宿主进程。
func TestCheckpointSiblingsAndEscalation(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	now := time.Now()
	for _, a := range []*acb.ACB{
		{ID: "parent", State: acb.Exited},
		{ID: "failed", Parent: "parent", State: acb.Failed, Created: now},
		{ID: "later", Parent: "parent", State: acb.Failed, Created: now.Add(time.Second)},
		{ID: "exited", Parent: "parent", State: acb.Exited, Created: now.Add(2 * time.Second)},
		{ID: "other", State: acb.Exited, Created: now.Add(3 * time.Second)},
	} {
		if err := st.PutACB(a); err != nil {
			t.Fatal(err)
		}
	}
	lc := lifecycle.NewManager(st, &cgroup.Manager{Root: filepath.Join(t.TempDir(), "absent")})
	if err := lc.Recover(); err != nil {
		t.Fatal(err)
	}
	sup := New(lc, st, 0, 0)
	sup.SetQuiet(true)
	a, err := lc.Get("failed")
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.laterSiblings(a); !reflect.DeepEqual(got, []string{"later"}) {
		t.Fatalf("兄弟=%v", got)
	}
	if err := st.SaveCheckpoint(a.ID, 7, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	if err := sup.restoreCheckpoint(a.ID); err != nil {
		t.Fatal(err)
	}
	got, err := lc.Get(a.ID)
	if err != nil || got.Step != 7 {
		t.Fatalf("检查点=%+v %v", got, err)
	}
	if err := sup.restoreCheckpoint("later"); err != nil {
		t.Fatal(err)
	}
	var parent, reason string
	lc.OnFailed = func(id, why string) { parent, reason = id, why }
	sup.SetStrategy("parent", Escalate)
	sup.OnFailure(a.ID, "crash")
	got, err = lc.Get(a.ID)
	if err != nil || got.State != acb.Exited || parent != "parent" || reason != "child failed: crash" {
		t.Fatalf("升级=%+v %s %s %v", got, parent, reason, err)
	}
	sup.OnFailure("unknown", "crash")
	sup.sleepBackoff(a.ID)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sup.restoreCheckpoint(a.ID); err == nil {
		t.Fatal("数据库关闭应返回错误")
	}
}
