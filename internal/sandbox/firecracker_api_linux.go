package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// FirecrackerAPI 操作服务端持有的单个 VMM 的 Unix 套接字。生命周期调用由该 VM 的所有者串行发起。
type FirecrackerAPI struct {
	Socket string
}

func (vm FirecrackerAPI) Pause(ctx context.Context) error {
	return vm.request(ctx, http.MethodPatch, "/vm", map[string]string{"state": "Paused"})
}

func (vm FirecrackerAPI) Resume(ctx context.Context) error {
	return vm.request(ctx, http.MethodPatch, "/vm", map[string]string{"state": "Resumed"})
}

// SavePaused 将已暂停 VM 的状态和完整内存写入服务端指定的私有目录，成功后返回子目录。
// 外部磁盘由调用方保留。保存结束后，原 VM 保持暂停，由调用方决定恢复或停止。
func (vm FirecrackerAPI) SavePaused(ctx context.Context, parent string) (string, error) {
	if !filepath.IsAbs(parent) {
		return "", errors.New("sandbox: 快照父目录需要绝对路径")
	}
	dir, err := os.MkdirTemp(parent, "snapshot-")
	if err != nil {
		return "", fmt.Errorf("sandbox: 新建快照目录: %w", err)
	}
	err = vm.request(ctx, http.MethodPut, "/snapshot/create", map[string]string{
		"snapshot_type": "Full", "snapshot_path": filepath.Join(dir, "state"), "mem_file_path": filepath.Join(dir, "memory"),
	})
	if err != nil {
		if cleanErr := os.RemoveAll(dir); cleanErr != nil {
			err = errors.Join(err, fmt.Errorf("清理未完成的快照: %w", cleanErr))
		}
		return "", err
	}
	return dir, nil
}

// Restore 在尚未启动 guest 的 VMM 内加载本服务产生的可信快照并继续执行。
func (vm FirecrackerAPI) Restore(ctx context.Context, dir string) error {
	return vm.restore(ctx, dir, "")
}

// RestoreWithVSock 在新 VMM 中为快照里的 vsock 设备指定独立的宿主套接字。
func (vm FirecrackerAPI) RestoreWithVSock(ctx context.Context, dir, socket string) error {
	if !filepath.IsAbs(socket) {
		return errors.New("sandbox: 恢复用的 vsock 需要绝对路径")
	}
	return vm.restore(ctx, dir, socket)
}

func (vm FirecrackerAPI) restore(ctx context.Context, dir, socket string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("sandbox: 快照目录需要绝对路径")
	}
	body := map[string]any{
		"snapshot_path": filepath.Join(dir, "state"),
		"mem_backend":   map[string]string{"backend_type": "File", "backend_path": filepath.Join(dir, "memory")},
		"resume_vm":     true,
	}
	if socket != "" {
		body["vsock_override"] = map[string]string{"uds_path": socket}
	}
	return vm.request(ctx, http.MethodPut, "/snapshot/load", body)
}

func (vm FirecrackerAPI) request(ctx context.Context, method, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("sandbox: 编码 %s 请求: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("sandbox: 构造 %s 请求: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", vm.Socket)
	}}
	client := http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sandbox: 调用 Firecracker %s: %w", path, err)
	}
	message, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return fmt.Errorf("sandbox: 读取 %s 响应 (%s): %w", path, resp.Status, err)
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("sandbox: Firecracker %s: %s: %s", path, resp.Status, message)
	}
	return nil
}
