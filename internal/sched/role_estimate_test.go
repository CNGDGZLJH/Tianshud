package sched

import (
	"errors"
	"testing"
	"time"
)

func TestRoleEstimateCompletionFailureKeepsReservation(t *testing.T) {
	s := New(Resources{CPU: 1, Mem: 1024}, nil)
	writeErr := errors.New("写入失败")
	s.UseRoleEstimates(nil, func(*Task, RoleEstimate) error { return writeErr })
	for _, task := range []*Task{
		{ID: "first", Role: "coder", Demand: Resources{CPU: 1}},
		{ID: "next", Role: "coder", Deps: []string{"first"}},
	} {
		if err := s.Submit(task); err != nil {
			t.Fatal(err)
		}
	}
	if started := s.Admit(); len(started) != 1 || started[0] != "first" {
		t.Fatalf("准入结果=%v", started)
	}
	if err := s.Complete("first", time.Second, 200); !errors.Is(err, writeErr) {
		t.Fatalf("完成错误=%v", err)
	}
	first, err := s.Get("first")
	if err != nil || first.State != Running || s.Admitted().CPU != 1 {
		t.Fatalf("事务失败后的任务=%+v，错误=%v，资源=%+v", first, err, s.Admitted())
	}
	if started := s.Admit(); len(started) != 0 {
		t.Fatalf("终态落盘失败后不应放行后继: %v", started)
	}
}
