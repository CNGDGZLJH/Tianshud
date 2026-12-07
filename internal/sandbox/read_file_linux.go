package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

const maxReadBytes = 1 << 20

var ErrInputNotAssigned = errors.New("sandbox: 未分配此输入文件")

// ReadFileRunner 只支持 read_file。服务端按已验证的 Agent 分配文件：
// 键是能力表检查过的逻辑路径，值必须是该路径的可信只读输入，不能由请求方提供。
// 调用期间映射只读，文件由分配方保持打开，不在运行时按名称重新查找。
// 没有分配表的 Agent 改从 Workdir 返回的任务工作目录读取（见 workdir_inputs_linux.go）。
type ReadFileRunner struct {
	Inputs  map[string]map[string]*os.File
	CanRead func(role, name string) bool
	// Workdir 由服务端按已验证的 Agent 身份返回 ACB 里的任务工作目录；为空表示只用分配表。
	Workdir func(agent string) (string, error)
}

func (ReadFileRunner) Level() Level { return L1 }

func (r ReadFileRunner) Run(ctx context.Context, s Spec) (Result, error) {
	if len(s.Cmd) >= 2 && (s.Cmd[0] == "list_dir" || s.Cmd[0] == "grep") {
		return r.search(ctx, s)
	}
	if s.Level != L1 || s.Policy == "" || s.Agent == "" || len(s.Cmd) != 2 || s.Cmd[0] != "read_file" ||
		s.Dir != "" || len(s.Env) != 0 || s.Cgroup != "" || s.Timeout < 0 {
		return Result{}, fmt.Errorf("sandbox: L1 只读执行器不支持此请求")
	}
	f := r.Inputs[s.Agent][s.Cmd[1]]
	if f == nil {
		if r.Inputs[s.Agent] != nil || r.Workdir == nil {
			return Result{}, ErrInputNotAssigned
		}
		wf, err := r.workdirInput(s.Agent, s.Cmd[1])
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = wf.Close() }()
		f = wf
	}
	info, err := f.Stat()
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: 检查只读输入: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxReadBytes {
		return Result{}, fmt.Errorf("sandbox: 输入必须是不超过 %d 字节的普通文件", maxReadBytes)
	}

	timeout := 5 * time.Second
	if s.Timeout > 0 && s.Timeout < timeout {
		timeout = s.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// 通过已分配的句柄取得独立读位置，沙箱只能从标准输入读取这个文件。
	input, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: 打开已分配的只读输入: %w", err)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--unshare-all", "--unshare-user",
		"--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--ro-bind", "/usr/bin/head", "/head", "--ro-bind-try", "/lib", "/lib",
		"--ro-bind-try", "/lib64", "/lib64", "--remount-ro", "/",
		"--", "/head", "-c", strconv.Itoa(maxReadBytes+1))
	cmd.Env = []string{}
	cmd.Stdin = input
	cmd.WaitDelay = time.Second
	start := time.Now()
	out, err := cmd.Output()
	if closeErr := input.Close(); closeErr != nil {
		return Result{}, fmt.Errorf("sandbox: 关闭本次读取句柄: %w", closeErr)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return Result{ExitCode: -1, TimedOut: true, Duration: time.Since(start)}, nil
	}
	if ctx.Err() != nil {
		return Result{}, fmt.Errorf("sandbox: 取消只读任务: %w", ctx.Err())
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return Result{}, fmt.Errorf("sandbox: L1 读取失败: %w: %s", err, ee.Stderr)
		}
		return Result{}, fmt.Errorf("sandbox: 启动 L1 只读执行器: %w", err)
	}
	if len(out) > maxReadBytes {
		return Result{}, fmt.Errorf("sandbox: 读取时输入超过 %d 字节", maxReadBytes)
	}
	return Result{Stdout: out, Duration: time.Since(start)}, nil
}
