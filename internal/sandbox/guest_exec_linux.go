package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"tianshu/guest/protocol"
)

// GuestCall 经 VM 的 vsock 发一个 exec、put、get 或 ping 请求，结果解到 out（规划书 5.5 节第 6 步）。
// guest 报的错是 *protocol.GuestError，连接、握手问题是普通错误。
func GuestCall(ctx context.Context, socket string, op byte, req, out any) error {
	_, err := guestSession(ctx, socket, func(c net.Conn, r *bufio.Reader) error {
		if err := protocol.WriteCall(c, op, req); err != nil {
			return err
		}
		return protocol.ReadResult(r, out)
	})
	return err
}

// GuestExec 在 VM 里执行命令。ctx 要比 req.TimeoutMS 宽，否则宿主先断开、拿不到结果。
func GuestExec(ctx context.Context, socket string, req protocol.ExecRequest) (protocol.ExecResult, error) {
	var res protocol.ExecResult
	err := GuestCall(ctx, socket, protocol.OpExec, req, &res)
	return res, err
}

// GuestPut 把文件写进 VM 的 /work 或 /tmp。
func GuestPut(ctx context.Context, socket, path string, data []byte, mode uint32) error {
	return GuestCall(ctx, socket, protocol.OpPut, protocol.PutRequest{Path: path, Data: data, Mode: mode}, nil)
}

// GuestGet 读 VM 里 /work 或 /tmp 下的文件。
func GuestGet(ctx context.Context, socket, path string) ([]byte, error) {
	var res protocol.GetResult
	err := GuestCall(ctx, socket, protocol.OpGet, protocol.GetRequest{Path: path}, &res)
	return res.Data, err
}

// GuestPing 确认 tsagent 能处理请求（比只读问候帧多走一个来回）。
func GuestPing(ctx context.Context, socket string) error {
	return GuestCall(ctx, socket, protocol.OpPing, nil, nil)
}

// GuestExecRunner 是 L3 的通用命令执行器：每个 Agent 独占一台 VM（Sockets 由宿主按已验证的身份登记），
// 命令在 VM 里执行，Spec.Dir 默认 /work。能力表把工具列进 snapshot_before 时，
// 执行器先给同一台 VM 打完整快照再执行（规划书定义 5.1 的「L3 是 VM 快照」），快照目录交给调用方。
type GuestExecRunner struct {
	Sockets   map[string]string
	Snapshots map[string]*GuestSnapshots // 键为同一台 VM 的 vsock 绝对路径
	// MaxTimeout 是单次命令的上限，Spec.Timeout 为 0 或更大时取它；默认 60 秒。
	MaxTimeout time.Duration
}

func (GuestExecRunner) Level() Level { return L3 }

func (r GuestExecRunner) Run(ctx context.Context, s Spec) (Result, error) {
	return r.run(ctx, s, false)
}

func (r GuestExecRunner) RunWithSnapshot(ctx context.Context, s Spec) (Result, error) {
	return r.run(ctx, s, true)
}

func (r GuestExecRunner) run(ctx context.Context, s Spec, snapshot bool) (Result, error) {
	if s.Level != L3 || s.Policy == "" || s.Agent == "" || len(s.Cmd) == 0 || s.Cgroup != "" || s.Timeout < 0 {
		return Result{}, errors.New("sandbox: L3 执行器不支持此请求")
	}
	socket := r.Sockets[s.Agent]
	if !filepath.IsAbs(socket) {
		return Result{}, errors.New("sandbox: 未给此 Agent 分配有效的虚拟机套接字")
	}
	limit := r.MaxTimeout
	if limit <= 0 {
		limit = time.Minute
	}
	timeout := limit
	if s.Timeout > 0 && s.Timeout < limit {
		timeout = s.Timeout
	}
	req := protocol.ExecRequest{Cmd: s.Cmd, Dir: s.Dir, Env: s.Env, TimeoutMS: timeout.Milliseconds()}
	if err := req.Validate(); err != nil {
		return Result{}, fmt.Errorf("sandbox: %w", err)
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
	// guest 按 TimeoutMS 自己杀进程，宿主多等 5 秒拿结果
	ctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	out, err := GuestExec(ctx, socket, req)
	if err != nil {
		return res, fmt.Errorf("sandbox: 在 guest 内执行 %s: %w", s.Cmd[0], err)
	}
	res.ExitCode, res.Stdout, res.Stderr = out.Exit, out.Stdout, out.Stderr
	res.Duration, res.TimedOut = time.Duration(out.MS)*time.Millisecond, out.TimedOut
	return res, nil
}

var _ Runner = GuestExecRunner{}
