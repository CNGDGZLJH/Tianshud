package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"tianshu/guest/protocol"
)

// GuestReadFileRunner 的映射由宿主分配，每个 Agent 独占一台 VM 及其只读输入目录。
type GuestReadFileRunner struct {
	Sockets   map[string]string
	Snapshots map[string]*GuestSnapshots // 键为同一台 VM 的 vsock 绝对路径，由宿主登记。
}

func (GuestReadFileRunner) Level() Level { return L3 }

func (r GuestReadFileRunner) Run(ctx context.Context, s Spec) (Result, error) {
	return r.run(ctx, s, false)
}

func (r GuestReadFileRunner) RunWithSnapshot(ctx context.Context, s Spec) (Result, error) {
	return r.run(ctx, s, true)
}

func (r GuestReadFileRunner) run(ctx context.Context, s Spec, snapshot bool) (Result, error) {
	if s.Level != L3 || s.Policy == "" || s.Agent == "" || len(s.Cmd) != 2 || s.Cmd[0] != "read_file" ||
		s.Dir != "" || len(s.Env) != 0 || s.Cgroup != "" || s.Timeout < 0 {
		return Result{}, errors.New("sandbox: L3 只读执行器不支持此请求")
	}
	socket := r.Sockets[s.Agent]
	if !filepath.IsAbs(socket) {
		return Result{}, errors.New("sandbox: 未给此 Agent 分配有效的虚拟机套接字")
	}
	var request bytes.Buffer
	if err := protocol.WriteReadFile(&request, s.Cmd[1]); err != nil {
		return Result{}, fmt.Errorf("sandbox: 构造 guest 读取请求: %w", err)
	}
	g := r.Snapshots[socket]
	if snapshot && g == nil {
		return Result{}, errors.New("sandbox: 此 VM 未配置执行前快照")
	}
	if g != nil {
		if !g.mu.TryLock() {
			return Result{}, errors.New("sandbox: 此 VM 正在处理其他工具调用")
		}
		defer g.mu.Unlock()
		if g.resumeError != nil {
			return Result{}, g.resumeError
		}
	}
	var res Result
	if snapshot {
		dir, err := g.save(ctx)
		res.SnapshotDir = dir
		if err != nil {
			return res, fmt.Errorf("sandbox: 准备执行前快照: %w", err)
		}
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
		if _, err := request.WriteTo(c); err != nil {
			return err
		}
		var err error
		data, err = protocol.ReadFileReply(reply)
		return err
	})
	elapsed := time.Since(start)
	if errors.Is(err, context.DeadlineExceeded) {
		res.ExitCode, res.TimedOut, res.Duration = -1, true, elapsed
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("sandbox: 在 guest 内读取文件: %w", err)
	}
	res.Stdout, res.Duration = data, elapsed
	return res, nil
}
