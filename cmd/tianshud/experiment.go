package main

import (
	"fmt"
	"regexp"

	"tianshu/internal/config"
	"tianshu/internal/sched"
)

var experimentCgroup = regexp.MustCompile(`^tianshu-bench-[a-z0-9]{8}$`)

func validateExperiment(exp *config.ExperimentConfig) error {
	if !experimentCgroup.MatchString(exp.Cgroup) {
		return fmt.Errorf("实验 cgroup 名称无效: %q", exp.Cgroup)
	}
	if exp.Order != "fifo" && exp.Order != "critical_path" {
		return fmt.Errorf("实验任务排序无效: %q", exp.Order)
	}
	if exp.MemoryMiB < 0 || exp.MemoryMiB > (1<<43)-1 {
		return fmt.Errorf("实验内存容量超出范围: %d MiB", exp.MemoryMiB)
	}
	return nil
}

// 剩余路径长于本任务的节点优先派发，叶节点留在普通队列。
func experimentWeight(t *sched.Task) int {
	if t.Rank > t.Est {
		return 800
	}
	return 100
}
