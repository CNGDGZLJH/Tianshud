package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tianshu/guest/protocol"
)

// GuestVersion 经服务端为这台 VM 配置的 vsock 后端发起一次就绪握手。
func GuestVersion(ctx context.Context, socket string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return guestSession(ctx, socket, nil)
}

func guestSession(ctx context.Context, socket string, call func(net.Conn, *bufio.Reader) error) (string, error) {
	if !filepath.IsAbs(socket) {
		return "", errors.New("sandbox: guest vsock 需要绝对路径")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return "", fmt.Errorf("sandbox: 连接 guest vsock: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", protocol.Port); err != nil {
		return "", fmt.Errorf("sandbox: 发起 vsock 握手: %w", errors.Join(ctx.Err(), err))
	}
	// Firecracker 的确认与 guest 的问候可能一次到达，须共用缓冲区。
	r := bufio.NewReaderSize(conn, 256)
	line, err := r.ReadSlice('\n')
	if err != nil {
		return "", fmt.Errorf("sandbox: 读取 vsock 确认: %w", errors.Join(ctx.Err(), err))
	}
	port, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\n"), "OK ")
	if n, err := strconv.ParseUint(port, 10, 32); !ok || err != nil || n == 0 {
		return "", errors.New("sandbox: Firecracker 未确认 vsock 连接")
	}
	v, err := protocol.ReadHello(r)
	if err != nil {
		return "", fmt.Errorf("sandbox: guest 握手失败: %w", errors.Join(ctx.Err(), err))
	}
	if call != nil {
		if err := call(conn, r); err != nil {
			return "", fmt.Errorf("sandbox: guest 工具调用失败: %w", errors.Join(ctx.Err(), err))
		}
	}
	return v, nil
}
