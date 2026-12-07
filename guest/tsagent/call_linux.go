//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"tianshu/guest/protocol"
)

// deadliner 是 vsock 连接（*os.File）上能放宽期限的那部分，测试里可以换成假的。
type deadliner interface {
	io.ReadWriter
	SetDeadline(time.Time) error
}

// serveCall 处理问候帧之后的一个请求：read_file 保持原来的应答格式，
// exec、put、get、ping 回 JSON 结果或错误（规划书 5.5 节第 6 步）。
func serveCall(c deadliner, root string) error {
	op, data, err := protocol.ReadCall(c)
	if err == io.EOF { // 只做就绪探测的宿主读完问候帧就关连接
		return nil
	}
	if err != nil {
		return fmt.Errorf("解析工具请求: %w", err)
	}
	if protocol.IsReadFile(op) {
		d, err := readInput(root, string(data))
		if err != nil {
			fmt.Fprintf(os.Stderr, "tsagent: 读取 %q 失败: %v\n", data, err)
			return protocol.WriteFileFailure(c)
		}
		return protocol.WriteFileReply(c, d)
	}
	var res any
	switch op {
	case protocol.OpPing:
		res = struct{}{}
	case protocol.OpExec:
		var req protocol.ExecRequest
		if err = json.Unmarshal(data, &req); err == nil {
			err = req.Validate()
		}
		if err == nil {
			// 命令可能跑得比连接默认的 5 秒久：按它自己的超时放宽这条连接的期限
			err = c.SetDeadline(time.Now().Add(time.Duration(req.TimeoutMS)*time.Millisecond + 5*time.Second))
		}
		if err == nil {
			res, err = execCommand(req)
		}
	case protocol.OpPut:
		var req protocol.PutRequest
		if err = json.Unmarshal(data, &req); err == nil {
			err = putFile(req)
		}
		res = struct{}{}
	case protocol.OpGet:
		var req protocol.GetRequest
		if err = json.Unmarshal(data, &req); err == nil {
			var d []byte
			d, err = getFile(req.Path)
			res = protocol.GetResult{Data: d}
		}
	}
	if err != nil {
		return protocol.WriteError(c, err.Error())
	}
	return protocol.WriteResult(c, res)
}

// capBuf 只留前 MaxOutputBytes 字节，多出来的丢掉并记下。
type capBuf struct {
	b         bytes.Buffer
	truncated bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	if room := protocol.MaxOutputBytes - c.b.Len(); len(p) > room {
		c.truncated = true
		c.b.Write(p[:max(room, 0)])
	} else {
		c.b.Write(p)
	}
	return len(p), nil
}

var baseEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LANG=C.UTF-8"}

// execCommand 在新的进程组里执行命令；超时杀掉整个进程组，结束后把组里剩下的也杀掉回收。
func execCommand(req protocol.ExecRequest) (protocol.ExecResult, error) {
	var res protocol.ExecResult
	dir := req.Dir
	if dir == "" {
		dir = "/work"
	}
	cmd := exec.Command(req.Cmd[0], req.Cmd[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, baseEnv...), req.Env...)
	cmd.Stdin = bytes.NewReader(req.Stdin)
	var stdout, stderr capBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("启动 %s: %w", req.Cmd[0], err)
	}
	pgid := cmd.Process.Pid
	var timedOut atomic.Bool
	timer := time.AfterFunc(time.Duration(req.TimeoutMS)*time.Millisecond, func() {
		timedOut.Store(true)
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	})
	waitErr := cmd.Wait()
	timer.Stop()
	_ = syscall.Kill(-pgid, syscall.SIGKILL) // 后台留下的子进程
	for {                                    // tsagent 是 PID 1 时，孤儿会过继给它，在这里回收
		pid, err := syscall.Wait4(-pgid, nil, syscall.WNOHANG, nil)
		if err != nil || pid <= 0 {
			break
		}
	}
	res.MS = time.Since(start).Milliseconds()
	res.Stdout, res.Stderr = stdout.b.Bytes(), stderr.b.Bytes()
	res.Truncated = stdout.truncated || stderr.truncated
	res.TimedOut = timedOut.Load()
	res.Exit = cmd.ProcessState.ExitCode() // 被信号杀掉时是 -1
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return res, fmt.Errorf("等待 %s: %w", req.Cmd[0], waitErr)
	}
	return res, nil
}

func putFile(req protocol.PutRequest) error {
	if err := protocol.GuestPath(req.Path); err != nil {
		return err
	}
	if len(req.Data) > protocol.MaxPutBytes {
		return errors.New("文件超过 put 上限")
	}
	mode := os.FileMode(req.Mode) & 0o777
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(req.Path), 0o755); err != nil {
		return fmt.Errorf("建目录: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(req.Path), ".put-")
	if err != nil {
		return fmt.Errorf("建临时文件: %w", err)
	}
	_, werr := tmp.Write(req.Data)
	err = errors.Join(werr, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), req.Path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("写 %s: %w", req.Path, err)
	}
	return nil
}

func getFile(p string) ([]byte, error) {
	if err := protocol.GuestPath(p); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("打开 %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("检查 %s: %w", p, err)
	}
	if !info.Mode().IsRegular() || info.Size() > protocol.MaxFileBytes {
		return nil, fmt.Errorf("%s 须为不超过 %d 字节的普通文件", p, protocol.MaxFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, protocol.MaxFileBytes+1))
	if err != nil || len(data) > protocol.MaxFileBytes {
		return nil, fmt.Errorf("读取 %s: %w", p, errors.Join(err, errors.New("超过上限")))
	}
	return data, nil
}

// initSystem 在 tsagent 作为 microVM 的 PID 1 时挂上运行需要的文件系统（make rootfs 做的根盘以它为 init）。
// /work 和 /tmp 是 tmpfs：Agent 在 VM 里改的文件都在 guest 内存里，跟着 VM 快照一起保存，
// 回滚就是恢复快照（定义 5.1 的「L3 是 VM 快照」）。不是 PID 1 时什么也不做。
func initSystem() error {
	if os.Getpid() != 1 {
		return nil
	}
	const nosuid, nodev, noexec = syscall.MS_NOSUID, syscall.MS_NODEV, syscall.MS_NOEXEC
	for _, m := range []struct {
		src, dst, fs string
		flags        uintptr
		data         string
	}{
		{"proc", "/proc", "proc", nosuid | nodev | noexec, ""},
		{"sysfs", "/sys", "sysfs", nosuid | nodev | noexec, ""},
		{"devtmpfs", "/dev", "devtmpfs", nosuid, "mode=0755"},
		{"tmpfs", "/tmp", "tmpfs", nosuid | nodev, "mode=1777"},
		{"tmpfs", "/work", "tmpfs", nosuid | nodev, "mode=0755"},
	} {
		if err := syscall.Mount(m.src, m.dst, m.fs, m.flags, m.data); err != nil && !errors.Is(err, syscall.EBUSY) {
			return fmt.Errorf("tsagent: 挂载 %s: %w", m.dst, err)
		}
	}
	for _, kv := range baseEnv {
		k, v, _ := bytes.Cut([]byte(kv), []byte("="))
		if err := os.Setenv(string(k), string(v)); err != nil {
			return err
		}
	}
	return nil
}
