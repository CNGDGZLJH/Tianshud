// Package sched 是资源感知的两级调度器（规划书第 4 章）：用户态做任务 DAG、
// 关键路径优先级和准入，内核态经 Enforcer 落实。
//
// 负责人：刘金河。模型网关的调度归安南，在 internal/gateway。
// 骨架：负责人可以整体改写。
package sched

// Class 是调度类别，和 bpf/sched_tianshu.bpf.c 里的 DSQ 编号一致。
type Class uint32

const (
	Critical   Class = 0 // 关键路径上的任务
	Normal     Class = 1
	Background Class = 2 // 等待中、被降级或低优先级的任务
)

// Enforcer 把用户态的调度决定落到内核（代码 4.1）。三条内核路线各实现一个：
// 路线一、二用 ScxEnforcer（sched_ext），路线三用 CgroupEnforcer（cpu.weight）。
type Enforcer interface {
	// SetClass 设置一个 cgroup（Agent 或某次工具调用）的类别。
	SetClass(cgroupPath string, c Class) error
	// Forget 在 cgroup 删除前调用，清理内核里的映射。
	Forget(cgroupPath string) error
	// Name 返回实现的名字，写进日志和实验记录。
	Name() string
}

// NoopEnforcer 什么都不做，用于开发和不需要 root 的测试。
type NoopEnforcer struct{}

func (NoopEnforcer) SetClass(string, Class) error { return nil }
func (NoopEnforcer) Forget(string) error          { return nil }
func (NoopEnforcer) Name() string                 { return "noop" }
