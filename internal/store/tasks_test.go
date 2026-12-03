package store

import (
	"path/filepath"
	"testing"
	"tianshu/internal/sched"
	"time"
)

func TestTaskGraphReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	capacity := sched.Resources{CPU: 1}
	s := sched.New(capacity, nil)
	s.Restore(nil, st.PutTask)
	for _, task := range []*sched.Task{{ID: "first", Demand: capacity}, {ID: "next", Deps: []string{"first"}}} {
		if err := s.Submit(task); err != nil {
			t.Fatal(err)
		}
	}
	s.Admit()
	s.SetAgent("first", "a-1")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	rows, err := st.LoadTasks()
	if err != nil {
		t.Fatal(err)
	}
	s = sched.New(capacity, nil)
	s.Restore(rows, st.PutTask)
	task, err := s.Get("first")
	if err != nil || task.AgentID != "a-1" || task.State != sched.Running || s.Admitted() != capacity {
		t.Fatalf("restored %+v: %v", task, err)
	}
	if starts := s.Admit(); len(starts) != 0 {
		t.Fatal(starts)
	}
	if err := s.Complete("first", time.Second, 0); err != nil {
		t.Fatal(err)
	}
	if starts := s.Admit(); len(starts) != 1 || starts[0] != "next" {
		t.Fatal(starts)
	}
}
