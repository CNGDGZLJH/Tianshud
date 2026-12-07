package store

import (
	"path/filepath"
	"testing"
	"time"

	"tianshu/internal/sched"
)

func TestRoleEstimateSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	sc := sched.New(sched.Resources{CPU: 1, Mem: 1024}, nil)
	sc.Restore(nil, st.PutTask)
	sc.UseRoleEstimates(nil, st.PutTaskCompletion)
	for _, sample := range []struct {
		id      string
		elapsed time.Duration
		peak    int64
	}{
		{"first", 10 * time.Second, 100}, {"second", 20 * time.Second, 200},
	} {
		if err := sc.Submit(&sched.Task{ID: sample.id, Role: "coder", Demand: sched.Resources{CPU: 1}}); err != nil {
			t.Fatal(err)
		}
		if got := sc.Admit(); len(got) != 1 {
			t.Fatalf("准入=%v", got)
		}
		if err := sc.Complete(sample.id, sample.elapsed, sample.peak); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	estimates, err := reopened.LoadRoleEstimates()
	if err != nil {
		t.Fatal(err)
	}
	if got := estimates["coder"]; got.Seconds != 13 || got.MemoryBytes != 130 {
		t.Fatalf("恢复估计=%+v", got)
	}
	tasks, err := reopened.LoadTasks()
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0].State != sched.Done || tasks[1].State != sched.Done {
		t.Fatalf("任务=%v", tasks)
	}
	restored := sched.New(sched.Resources{CPU: 1, Mem: 1024}, nil)
	restored.Restore(tasks, reopened.PutTask)
	restored.UseRoleEstimates(estimates, reopened.PutTaskCompletion)
	if err := restored.Submit(&sched.Task{ID: "next", Role: "coder"}); err != nil {
		t.Fatal(err)
	}
	next, err := restored.Get("next")
	if err != nil || next.Rank != 13 || next.Demand.Mem != 260 {
		t.Fatalf("恢复后的任务=%+v，错误=%v", next, err)
	}
	if err := restored.Submit(&sched.Task{ID: "explicit", Role: "coder", Demand: sched.Resources{Mem: 500}}); err != nil {
		t.Fatal(err)
	}
	explicit, err := restored.Get("explicit")
	if err != nil || explicit.Demand.Mem != 500 {
		t.Fatalf("显式需求任务=%+v，错误=%v", explicit, err)
	}
}
