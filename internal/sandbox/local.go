package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// LocalRunner 直接在宿主机上起子进程，不做任何隔离（L0）。只用于开发和测试。
type LocalRunner struct{}

func (LocalRunner) Level() Level { return L0 }

// Run 执行命令，超时后杀掉进程。命令本身的非零退出码不算错误，记在 Result.ExitCode 里。
func (LocalRunner) Run(ctx context.Context, s Spec) (Result, error) {
	if s.Level != L0 {
		return Result{}, fmt.Errorf("sandbox: 本地执行器仅支持 L0，请求为 L%d", s.Level)
	}
	if len(s.Cmd) == 0 {
		return Result{}, errors.New("sandbox: 命令为空")
	}
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, s.Cmd[0], s.Cmd[1:]...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb

	start := time.Now()
	err := cmd.Run()
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes(), Duration: time.Since(start)}
	if ctx.Err() == context.DeadlineExceeded {
		res.TimedOut, res.ExitCode = true, -1
		return res, nil
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		return res, fmt.Errorf("sandbox: 启动 %q 失败: %w", s.Cmd[0], err)
	}
	return res, nil
}
