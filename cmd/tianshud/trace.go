package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"tianshu/internal/obs"
	"tianshu/internal/obs/ebpf"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
	"tianshu/internal/store"
)

// callCgroups 是工具调用专用 cgroup 的目录（相对 Agent cgroup 根）。
const callCgroups = "calls"

// openTrace 打开任务树（规划书 8.7 节，data_dir/trace.db），并给工具执行器装上 Trace 钩子：
// 每次工具调用在任务树里记一个节点；接上了 eBPF 且以 root 运行时，再给这次调用建一个 cgroup，
// 支持的执行器把命令放进去，内核事件就能认到这次调用上。打不开库时只记一条警告，不影响服务。
func openTrace(dataDir, cgRoot string, st *store.Store, hub *obs.Hub, exec *policy.Executor, bridge *ebpf.Bridge) func() {
	tr, err := obs.OpenTracer(filepath.Join(dataDir, "trace.db"), hub, func(agent string) (string, string, bool) {
		a, err := st.GetACB(agent)
		if err != nil || a == nil {
			return "", "", false
		}
		return a.TaskID, a.Parent, true
	})
	if err != nil {
		slog.Warn("任务树不可用", "err", err)
		return func() {}
	}
	useCgroup := bridge != nil && os.Geteuid() == 0
	if useCgroup {
		dir := filepath.Join(cgRoot, callCgroups)
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			slog.Warn("建工具调用的 cgroup 目录，工具进程不按调用认领", "err", err)
			useCgroup = false
		}
	}
	exec.Trace = func(agent, role, tool string) (string, func(sandbox.Result, error)) {
		call, done := tr.ToolStart(agent, role, tool)
		cg := ""
		if useCgroup {
			rel := filepath.Join(callCgroups, call)
			path := filepath.Join(cgRoot, rel)
			if err := os.Mkdir(path, 0o755); err == nil {
				if err := bridge.Watch(path, agent, call); err == nil {
					cg = rel
				} else {
					_ = os.Remove(path)
				}
			}
		}
		return cg, func(res sandbox.Result, err error) {
			done(res.ExitCode, res.TimedOut, err)
			if cg == "" {
				return
			}
			// ring buffer 里可能还有这次调用的事件没读，过一会儿再移出受管表、删 cgroup（还有进程就留着）
			time.AfterFunc(2*time.Second, func() {
				bridge.Unwatch(call)
				_ = os.Remove(filepath.Join(cgRoot, cg))
			})
		}
	}
	slog.Info("任务树已打开", "db", filepath.Join(dataDir, "trace.db"), "call_cgroups", useCgroup)
	return func() {
		if err := tr.Close(); err != nil {
			slog.Warn("关闭任务树", "err", err)
		}
		if n := tr.Dropped.Load(); n > 0 {
			slog.Warn("任务树丢了事件（订阅通道满）", "n", n)
		}
	}
}
