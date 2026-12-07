package sched

// RoleEstimate 记录同一角色成功任务的耗时和峰值内存估计。
type RoleEstimate struct {
	Seconds     float64
	MemoryBytes float64
}

// UseRoleEstimates 在开始准入前恢复角色估计，并接入任务完成事务。
func (s *Sched) UseRoleEstimates(estimates map[string]RoleEstimate, save func(*Task, RoleEstimate) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roleEst = make(map[string]RoleEstimate, len(estimates))
	for role, estimate := range estimates {
		s.roleEst[role] = estimate
	}
	s.saveCompletion = save
	for _, task := range s.tasks {
		s.applyRoleDuration(task)
	}
	s.recomputeRanksLocked()
}

func (s *Sched) applyRoleDuration(task *Task) {
	if seconds := s.roleEst[task.Role].Seconds; seconds > 0 && task.State != Done && task.State != Failed {
		s.est[task.ID] = seconds
	}
}

func smooth(previous, measured float64) float64 {
	if measured <= 0 {
		return previous
	}
	if previous <= 0 {
		return measured
	}
	return AlphaEMA*measured + (1-AlphaEMA)*previous
}
