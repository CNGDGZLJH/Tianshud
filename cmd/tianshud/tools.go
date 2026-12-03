package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
		os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("打开工具审计日志: %w", err)
	}
	files = append(files, audit)
	ready = true
	service := &api.ToolService{
		Executor: &policy.Executor{Policies: policies, Tools: map[string]policy.ToolBuilder{
			"read_file": policy.BuildReadFile, "list_dir": policy.BuildListDir, "grep": policy.BuildGrep,
		}, Runners: []sandbox.Runner{sandbox.ReadFileRunner{Inputs: inputs, CanRead: policies.CanRead}}},
		Results: ctxmgr.NewManager(), Audit: obs.NewToolAudit(audit, events),
	}
	if cfg.M1WorkRoot != "" {
		service.Executor.Tools["bash"] = policy.BuildM1Command
		service.Executor.Runners = []sandbox.Runner{&sandbox.WorkspaceRunner{Root: cfg.M1WorkRoot, Lookup: func(id string) (string, error) {
			a, err := st.GetACB(id)
			if err != nil {
				return "", err
			}
			return a.Workdir, nil
		}}}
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
