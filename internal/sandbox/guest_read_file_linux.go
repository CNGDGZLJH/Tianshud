package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"tianshu/guest/protocol"
)

// GuestReadFileRunner 的映射由宿主分配，每个 Agent 独占一台 VM 及其只读输入目录。
type GuestReadFileRunner struct {
	Sockets map[string]string
}

func (GuestReadFileRunner) Level() Level { return L3 }

func (r GuestReadFileRunner) Run(ctx context.Context, s Spec) (Result, error) {
	if s.Level != L3 || s.Policy == "" || s.Agent == "" || len(s.Cmd) != 2 || s.Cmd[0] != "read_file" ||
		s.Dir != "" || len(s.Env) != 0 || s.Cgroup != "" || s.Timeout < 0 {
		return Result{}, errors.New("sandbox: L3 只读执行器不支持此请求")
	}
	socket := r.Sockets[s.Agent]
	if socket == "" {
		return Result{}, errors.New("sandbox: 未给此 Agent 分配虚拟机")
	}
	timeout := 5 * time.Second
	if s.Timeout > 0 && s.Timeout < timeout {
		timeout = s.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	var data []byte
	_, err := guestSession(ctx, socket, func(c net.Conn, reply *bufio.Reader) error {
		if err := protocol.WriteReadFile(c, s.Cmd[1]); err != nil {
			return err
		}
		var err error
		data, err = protocol.ReadFileReply(reply)
		return err
	})
	elapsed := time.Since(start)
	if errors.Is(err, context.DeadlineExceeded) {
		return Result{ExitCode: -1, TimedOut: true, Duration: elapsed}, nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: 在 guest 内读取文件: %w", err)
	}
	return Result{Stdout: data, Duration: elapsed}, nil
}
