// feedback.go 是 tianshud 的 PSI 反馈环（规划书 4.5、3 章步骤 8）：
// 每秒读 memory.pressure，按 PressureGate 的决策对 Agent 做降级/挂起/恢复。
//   - 暂停准入由 sc.SetAdmitGate(gate.AdmitAllowed) 接进调度器；
//   - DemoteWaiting：把 WAITING 的 Agent 降到后台类（cpu.weight）；
//   - Suspend（进挂起档边沿）：挑优先级最低的 Agent 挂起；
//   - 回到正常档：按优先级逐个恢复被挂起的 Agent。
package main

import (
	"log/slog"

	"tianshu/internal/acb"
	"tianshu/internal/sched"
)

// feedback 持有反馈环所需的依赖（函数化便于测试注入）。
type feedback struct {
	frozen        map[string]bool
	demoted       map[string]bool
	restoreWeight func(string, int) error
	list          func() []*acb.ACB
	suspend       func(string) error
	resume        func(string) error
	enforcer      sched.Enforcer
	gate          *sched.PressureGate
	pressurePath  string // 如 /sys/fs/cgroup/tianshu/memory.pressure
}

// step 读一次压力并执行相应动作。读不到压力文件时跳过（不致命）。
func (f *feedback) step() {
	p, err := sched.ReadPressure(f.pressurePath)
	if err != nil {
		return // 内核未暴露 PSI 或 cgroup 未建：保持现状
	}
	d := f.gate.Update(p.SomeAvg10)
	agents := f.list()

	if f.frozen == nil {
		f.frozen = make(map[string]bool)
	}
	if f.demoted == nil {
		f.demoted = make(map[string]bool)
	}
	var resumable []*acb.ACB
	for _, a := range agents {
		if a.State != acb.Suspended {
			delete(f.frozen, a.ID)
		} else if f.frozen[a.ID] {
			resumable = append(resumable, a)
		}
		if a.State == acb.Exited {
			delete(f.demoted, a.ID)
			continue
		}
		if d.DemoteWaiting && a.State == acb.Waiting {
			if !f.demoted[a.ID] {
				if err := f.enforcer.SetClass(a.CgroupPath, sched.Background); err != nil {
					slog.Warn("psi: 降级失败", "id", a.ID, "err", err)
				} else {
					f.demoted[a.ID] = true
				}
			}
		} else if f.demoted[a.ID] && f.restoreWeight != nil {
			weight := a.Quota.CPUWeight
			if weight == 0 {
				weight = 100
			}
			if err := f.restoreWeight(a.ID, weight); err != nil {
				slog.Warn("psi: 恢复权重失败", "id", a.ID, "err", err)
			} else {
				delete(f.demoted, a.ID)
			}
		}
	}

	if d.Suspend {
		if id := lowestPriorityActive(agents); id != "" {
			if err := f.suspend(id); err != nil {
				slog.Warn("psi: 挂起失败", "agent", id, "err", err)
			} else {
				f.frozen[id] = true
				slog.Info("psi: 内存压力挂起 Agent", "agent", id, "avg10", p.SomeAvg10)
			}
		}
	}

	// 正常档：按优先级逐个恢复（每 tick 一个，最高优先级先）。
	if d.Level == 0 {
		if id := highestPrioritySuspended(resumable); id != "" {
			if err := f.resume(id); err != nil {
				slog.Warn("psi: 恢复失败", "agent", id, "err", err)
			} else {
				delete(f.frozen, id)
				slog.Info("psi: 压力回落恢复 Agent", "agent", id)
			}
		}
	}
}

// lowestPriorityActive 挑优先级最低、可挂起的 Agent（非 SUSPENDED/EXITED/FAILED）。
func lowestPriorityActive(agents []*acb.ACB) string {
	best := ""
	bestPri := 0
	for _, a := range agents {
		if !acb.CanTransit(a.State, acb.Suspended) {
			continue
		}
		if best == "" || a.Priority < bestPri {
			best, bestPri = a.ID, a.Priority
		}
	}
	return best
}

// highestPrioritySuspended 挑优先级最高的被挂起 Agent。
func highestPrioritySuspended(agents []*acb.ACB) string {
	best := ""
	bestPri := 0
	for _, a := range agents {
		if a.State != acb.Suspended {
			continue
		}
		if best == "" || a.Priority > bestPri {
			best, bestPri = a.ID, a.Priority
		}
	}
	return best
}
