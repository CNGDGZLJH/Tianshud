package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"tianshu/internal/sandbox"
)

var (
	ErrToolDenied      = errors.New("policy: 无权执行工具")
	ErrToolUnavailable = errors.New("policy: 工具执行条件未就绪")
	ErrToolArgs        = errors.New("policy: 工具参数无效")
	// ErrApprovalRequired 表示视图里有不可信内容，这个工具要人工审批（8.4 节）；审批入口未做，先拒绝。
	ErrApprovalRequired = errors.New("policy: 上下文里有不可信内容，此工具需要人工审批")
)

// ToolBuilder 由服务端按工具名注册，负责校验不可信参数并构造命令。
type ToolBuilder func(c *Capability, args map[string]any) (sandbox.Spec, error)

// Executor 的能力表、工具及执行器均由守护进程提供，不接受请求方指定。
type Executor struct {
	Policies *Directory
	Tools    map[string]ToolBuilder
	Runners  []sandbox.Runner
	// Trace 在每次工具调用开始时调用（观测，规划书 8.7 节）：返回这次调用专用的 cgroup
	// （相对 /sys/fs/cgroup/tianshu，空表示不放），以及调用结束时的回调。不设就不记。
	// 只有声明了 JoinsCgroup 的执行器才会把进程放进这个 cgroup，其余执行器照常执行。
	Trace func(agent, role, tool string) (cgroup string, done func(sandbox.Result, error))
	// Tainted 报告 Agent 当前视图里有没有不可信段；为 nil 时不做污点检查（taint_approval 关闭）。
	Tainted func(agent string) bool
}

// RunTool 执行已验证身份的 Agent 的工具请求。role 必须来自服务端的身份记录。
func (e *Executor) RunTool(ctx context.Context, agent, role, tool string, args map[string]any) (sandbox.Result, error) {
	if e.Trace == nil {
		return e.runTool(ctx, agent, role, tool, args, "")
	}
	cg, done := e.Trace(agent, role, tool)
	res, err := e.runTool(ctx, agent, role, tool, args, cg)
	done(res, err)
	return res, err
}

func (e *Executor) runTool(ctx context.Context, agent, role, tool string, args map[string]any, cg string) (sandbox.Result, error) {
	if e.Policies == nil {
		return sandbox.Result{}, fmt.Errorf("%w: 未加载能力表", ErrToolUnavailable)
	}
	c := e.Policies.roles[role]
	if d := c.CheckTool(agent, role, tool, args); !d.Allow || d.Ask {
		return sandbox.Result{}, fmt.Errorf("%w: %s", ErrToolDenied, d.Reason)
	}
	if e.Tainted != nil && slices.Contains(c.Taint.ApproveIfTainted, tool) && e.Tainted(agent) {
		return sandbox.Result{}, fmt.Errorf("%w: %s", ErrApprovalRequired, tool)
	}
	level, ok := c.Sandbox.ByTool[tool]
	if !ok {
		level = c.Sandbox.Default
	}
	if level < int(sandbox.L1) || level > int(sandbox.L3) {
		return sandbox.Result{}, fmt.Errorf("%w: %s 的 L%d 不是隔离级别", ErrToolUnavailable, tool, level)
	}
	r := e.runner(sandbox.Level(level))
	if r == nil {
		return sandbox.Result{}, fmt.Errorf("%w: 未配置 L%d 执行器", ErrToolUnavailable, level)
	}
	run := r.Run
	if slices.Contains(c.Tools.SnapshotBefore, tool) {
		protected, ok := r.(interface {
			RunWithSnapshot(context.Context, sandbox.Spec) (sandbox.Result, error)
		})
		// L3 的快照是 VM 快照；L1 的检查点是工作目录副本（规划书定义 5.1），执行器要明确声明。
		_, dirCheckpoint := r.(interface{ DirCheckpoint() })
		snapshotLevel := r.Level() == sandbox.L3 || r.Level() == sandbox.L1 && dirCheckpoint
		if !ok || !snapshotLevel {
			return sandbox.Result{}, fmt.Errorf("%w: %s 需要支持执行前快照的执行器（L3 或带目录检查点的 L1）", ErrToolUnavailable, tool)
		}
		run = protected.RunWithSnapshot
	}
	build := e.Tools[tool]
	if build == nil {
		return sandbox.Result{}, fmt.Errorf("%w: 未注册工具 %s", ErrToolUnavailable, tool)
	}
	spec, err := build(c, args)
	if err != nil {
		return sandbox.Result{}, fmt.Errorf("policy: 构造 %s 命令: %w", tool, err)
	}
	spec.Agent, spec.Level, spec.Policy = agent, sandbox.Level(level), c.Role
	if _, ok := r.(interface{ JoinsCgroup() }); ok && cg != "" {
		spec.Cgroup = cg
	}
	res, err := run(ctx, spec)
	if err != nil {
		return res, fmt.Errorf("policy: 在 L%d 执行 %s: %w", level, tool, err)
	}
	return res, nil
}

func (e *Executor) runner(level sandbox.Level) sandbox.Runner {
	for _, r := range e.Runners {
		if r != nil && r.Level() == level {
			return r
		}
	}
	return nil
}
