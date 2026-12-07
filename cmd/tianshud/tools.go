package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"tianshu/internal/acb"
	"tianshu/internal/api"
	"tianshu/internal/config"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
	"tianshu/internal/store"
)

// openTools 在服务启动时固定输入句柄，HTTP 请求没有指定宿主文件的入口。
func openTools(cfg *config.Config, st *store.Store, assignments []string, events *obs.Hub) (*api.ToolService, func(), error) {
	dir := cfg.PoliciesDir
	if dir == "" {
		dir = "policies"
	}
	policies, err := policy.LoadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("加载工具策略: %w", err)
	}
	slog.Info("能力表全部校验通过", "dir", dir, "roles", policies.Roles())
	var files []*os.File
	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	ready := false
	defer func() {
		if !ready {
			closeAll()
		}
	}()
	inputs := make(map[string]map[string]*os.File)
	for _, assignment := range assignments {
		agent, rest, _ := strings.Cut(assignment, ":")
		name, host, ok := strings.Cut(rest, "=")
		if !ok || agent == "" || !fs.ValidPath(name) || name == "." || !filepath.IsAbs(host) || inputs[agent][name] != nil {
			return nil, nil, fmt.Errorf("tool-input 需要唯一的 Agent:逻辑路径=宿主绝对路径")
		}
		a, err := st.GetACB(agent)
		if err != nil {
			return nil, nil, fmt.Errorf("确认输入归属 %s: %w", agent, err)
		}
		if a.State == acb.Exited || a.State == acb.Failed {
			return nil, nil, fmt.Errorf("不能给终态 Agent %s 分配输入", agent)
		}
		f, err := os.OpenFile(host, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("打开 %s 的输入 %s: %w", agent, name, err)
		}
		files = append(files, f)
		info, err := f.Stat()
		if err != nil {
			return nil, nil, fmt.Errorf("检查 %s 的输入 %s: %w", agent, name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("分配给 %s 的 %s 必须是普通文件", agent, name)
		}
		if inputs[agent] == nil {
			inputs[agent] = make(map[string]*os.File)
		}
		inputs[agent][name] = f
	}
	audit, err := os.OpenFile(filepath.Join(cfg.DataDir, "tool-audit.jsonl"),
		os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("打开工具审计日志: %w", err)
	}
	files = append(files, audit)
	toolAudit, err := obs.OpenToolAudit(audit, events)
	if err != nil {
		return nil, nil, fmt.Errorf("接续工具审计日志的哈希链: %w", err)
	}
	// 最后一行没有后继，改了它链上看不出来；把末端哈希留在服务日志里，tsctl audit verify 时对照
	slog.Info("审计链末端", "file", audit.Name(), "head", toolAudit.Head())
	ready = true
	workdir := func(id string) (string, error) {
		a, err := st.GetACB(id)
		if err != nil {
			return "", err
		}
		return a.Workdir, nil
	}
	service := &api.ToolService{
		Executor: &policy.Executor{Policies: policies, Tools: map[string]policy.ToolBuilder{
			"read_file": policy.BuildReadFile, "list_dir": policy.BuildListDir, "grep": policy.BuildGrep,
		}, Runners: []sandbox.Runner{sandbox.ReadFileRunner{Inputs: inputs, CanRead: policies.CanRead, Workdir: workdir}}},
		Results: ctxmgr.NewManager(), Audit: toolAudit,
	}
	if cfg.TaintApproval {
		// 守护进程随后会把 Results 换成共用的上下文管理器，这里调用时再取。
		service.Executor.Tainted = func(agent string) bool { return service.ViewTainted(agent) }
	}
	if cfg.M1WorkRoot != "" {
		// bash：M1 白名单命令照旧走工作区执行器，其余命令走通用 L1 受限执行（issue #7）。
		bash, err := openBashRunner(cfg, &sandbox.WorkspaceRunner{Root: cfg.M1WorkRoot, CgroupRoot: agentCgroupRoot, Lookup: workdir}, workdir)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, bash.log)
		service.Executor.Tools["bash"] = policy.BuildBash
		service.Executor.Runners = []sandbox.Runner{bash.runner}
	}
	if cfg.L3.Firecracker != "" {
		// L3：能力表里列为 L3 的工具进 microVM；没有专门构造器的 bash 走通用 bash（只在 L3 执行）
		runner, stopL3, err := openL3(cfg, st)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		service.Executor.Runners = append(service.Executor.Runners, runner)
		if service.Executor.Tools["bash"] == nil {
			service.Executor.Tools["bash"] = policy.BuildShell
		}
		closeFiles := closeAll
		closeAll = func() {
			stopL3()
			closeFiles()
		}
	}
	return service, closeAll, nil
}

type bashRunner struct {
	runner *sandbox.BashRunner
	log    *os.File
}

// openBashRunner 装配通用 bash 的 L1 执行器：快照放 data_dir/l1-snapshots，
// 每次执行的记录（退出码、超时、OOM 次数、快照、回滚）追加到 data_dir/bash-exec.jsonl。
// 以 root 运行时每次执行单独建工具 cgroup（/sys/fs/cgroup/tianshu/tools 下），限制内存和进程数。
func openBashRunner(cfg *config.Config, next sandbox.Runner, lookup func(string) (string, error)) (*bashRunner, error) {
	log, err := os.OpenFile(filepath.Join(cfg.DataDir, "bash-exec.jsonl"),
		os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开 bash 执行记录: %w", err)
	}
	var mu sync.Mutex
	r := &sandbox.BashRunner{
		Root: cfg.M1WorkRoot, Lookup: lookup, Next: next,
		SnapshotRoot: filepath.Join(cfg.DataDir, "l1-snapshots"),
		Record: func(rec sandbox.BashRecord) {
			b, err := json.Marshal(rec)
			if err != nil {
				slog.Error("编码 bash 执行记录", "err", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if _, err := log.Write(append(b, '\n')); err != nil {
				slog.Error("写 bash 执行记录", "err", err)
			}
		},
	}
	if os.Geteuid() == 0 {
		r.CgroupParent = "/sys/fs/cgroup/tianshu/tools"
		r.CgroupRoot = agentCgroupRoot // 接上 eBPF 时用工具调用的受管 cgroup（trace.go）
	}
	return &bashRunner{runner: r, log: log}, nil
}

// agentCgroupRoot 是 Agent cgroup 的根，工具调用的 cgroup 建在它的 calls/ 下（见 trace.go）。
const agentCgroupRoot = "/sys/fs/cgroup/tianshu"
