// enforcer_cgroup.go 是 Enforcer 的路线三实现（规划书 4.7 代码 4.2）：
// 内核不支持 sched_ext 时，把调度类别翻译成 cgroup v2 的 cpu.weight。
package sched

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// CgroupEnforcer 用 cpu.weight 表达类别（代码 4.2）。
// Weights 下标对应 Class：0 关键 / 1 普通 / 2 后台，例如 {800, 100, 10}。
type CgroupEnforcer struct {
	Weights [3]int
}

// NewCgroupEnforcer 返回规划书示例权重 {800, 100, 10}。
func NewCgroupEnforcer() CgroupEnforcer {
	return CgroupEnforcer{Weights: [3]int{800, 100, 10}}
}

// SetClass 把类别写进 cgroupPath/cpu.weight（绝对路径，如
// /sys/fs/cgroup/tianshu/a-1）。cpu.weight 合法范围 1..10000。
func (e CgroupEnforcer) SetClass(cgroupPath string, c Class) error {
	if c > Background {
		return fmt.Errorf("sched: 未知调度类别 %d", c)
	}
	w := e.Weights[c]
	if w < 1 || w > 10000 {
		return fmt.Errorf("sched: cpu.weight %d 超出 1..10000", w)
	}
	path := filepath.Join(cgroupPath, "cpu.weight")
	if err := os.WriteFile(path, []byte(strconv.Itoa(w)), 0o644); err != nil {
		return fmt.Errorf("sched: 写 %s: %w", path, err)
	}
	return nil
}

// Forget 在 cgroup 删除前调用。cpu.weight 随目录消失，无内核映射需清理。
func (e CgroupEnforcer) Forget(string) error { return nil }

// Name 返回实现名，写进日志和实验记录。
func (e CgroupEnforcer) Name() string { return "cgroup" }

var _ Enforcer = CgroupEnforcer{}
