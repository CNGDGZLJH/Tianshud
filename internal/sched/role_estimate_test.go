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

// 角色估计只填进准入需求并打上标记；调用方显式声明的内存需求保持原值、不打标记。
func TestRoleEstimateMemoryOnlyForAdmission(t *testing.T) {
	s := New(Resources{CPU: 4, Mem: 1 << 30}, nil)
	s.UseRoleEstimates(map[string]RoleEstimate{"coder": {Seconds: 1, MemoryBytes: 1000}}, nil)
	est := &Task{ID: "est", Role: "coder"}
	own := &Task{ID: "own", Role: "coder", Demand: Resources{Mem: 300}}
	for _, task := range []*Task{est, own} {
		if err := s.Submit(task); err != nil {
			t.Fatal(err)
		}
	}
	if est.Demand.Mem != 2000 || !est.MemEstimated {
		t.Fatalf("估计的需求=%v 标记=%v", est.Demand.Mem, est.MemEstimated)
	}
	if own.Demand.Mem != 300 || own.MemEstimated {
		t.Fatalf("显式需求=%v 标记=%v", own.Demand.Mem, own.MemEstimated)
	}
}
