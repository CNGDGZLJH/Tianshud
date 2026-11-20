package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

const maxReadBytes = 1 << 20

// ReadFileRunner 只支持 read_file。服务端按已验证的 Agent 分配文件：
// 键是能力表检查过的逻辑路径，值必须是该路径的可信只读输入，不能由请求方提供。
// 调用期间映射只读，文件由分配方保持打开，不在运行时按名称重新查找。
type ReadFileRunner struct {
	Inputs map[string]map[string]*os.File
}

func (ReadFileRunner) Level() Level { return L1 }

func (r ReadFileRunner) Run(ctx context.Context, s Spec) (Result, error) {
	if s.Level != L1 || s.Policy == "" || s.Agent == "" || len(s.Cmd) != 2 || s.Cmd[0] != "read_file" ||
		s.Dir != "" || len(s.Env) != 0 || s.Cgroup != "" || s.Timeout < 0 {
		return Result{}, fmt.Errorf("sandbox: L1 只读执行器不支持此请求")
	}
	f := r.Inputs[s.Agent][s.Cmd[1]]
	if f == nil {
		return Result{}, fmt.Errorf("sandbox: 未分配此输入文件")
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
	// 只挂载固定读取程序、系统运行库和本次输入；不挂载仓库、宿主 /proc 或用户目录。
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--unshare-all", "--unshare-user",
		"--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--ro-bind", "/usr/bin/head", "/head", "--ro-bind-try", "/lib", "/lib",
		"--ro-bind-try", "/lib64", "/lib64", "--ro-bind-fd", "3", "/input",
		"--remount-ro", "/", "--", "/head", "-c", strconv.Itoa(maxReadBytes+1), "/input")
	cmd.Env = []string{}
	cmd.ExtraFiles = []*os.File{f}
	cmd.WaitDelay = time.Second
	start := time.Now()
	out, err := cmd.Output()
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
