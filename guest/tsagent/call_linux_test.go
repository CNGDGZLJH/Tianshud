//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tianshu/guest/protocol"
)

// pipeConn 把请求放进 in、把回复收进 out，SetDeadline 什么也不做。
type pipeConn struct {
	in  *bytes.Buffer
	out bytes.Buffer
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.in.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.out.Write(b) }
func (p *pipeConn) SetDeadline(time.Time) error { return nil }

func call(t *testing.T, op byte, req, out any) error {
	t.Helper()
	c := &pipeConn{in: &bytes.Buffer{}}
	if err := protocol.WriteCall(c.in, op, req); err != nil {
		t.Fatal(err)
	}
	if err := serveCall(c, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return protocol.ReadResult(&c.out, out)
}

func TestServeExec(t *testing.T) {
	var r protocol.ExecResult
	err := call(t, protocol.OpExec, protocol.ExecRequest{
		Cmd: []string{"sh", "-c", "cat; echo err >&2; exit 3"}, Dir: t.TempDir(), Stdin: []byte("in\n"), TimeoutMS: 5000,
	}, &r)
	if err != nil || r.Exit != 3 || string(r.Stdout) != "in\n" || string(r.Stderr) != "err\n" || r.TimedOut {
		t.Fatalf("exec：%+v %v", r, err)
	}
	// 超时：整个进程组被杀，包括后台子进程
	start := time.Now()
	err = call(t, protocol.OpExec, protocol.ExecRequest{Cmd: []string{"sh", "-c", "sleep 30 & sleep 30"}, Dir: t.TempDir(), TimeoutMS: 200}, &r)
	if err != nil || !r.TimedOut || r.Exit != -1 || time.Since(start) > 5*time.Second {
		t.Fatalf("超时：%+v %v（用时 %v）", r, err, time.Since(start))
	}
	// 输出截断
	err = call(t, protocol.OpExec, protocol.ExecRequest{Cmd: []string{"head", "-c", "2000000", "/dev/zero"}, Dir: t.TempDir(), TimeoutMS: 5000}, &r)
	if err != nil || !r.Truncated || len(r.Stdout) != protocol.MaxOutputBytes {
		t.Fatalf("截断：%d %v %v", len(r.Stdout), r.Truncated, err)
	}
	// 命令不存在是 guest 报的错，不是传输错误
	var ge *protocol.GuestError
	if err := call(t, protocol.OpExec, protocol.ExecRequest{Cmd: []string{"/no/such"}, Dir: "/", TimeoutMS: 100}, &r); !errors.As(err, &ge) {
		t.Fatalf("命令不存在：%v", err)
	}
}

func TestServePutGetPing(t *testing.T) {
	if err := call(t, protocol.OpPing, nil, nil); err != nil {
		t.Fatal(err)
	}
	var ge *protocol.GuestError
	if err := call(t, protocol.OpPut, protocol.PutRequest{Path: "/etc/x", Data: []byte("1")}, nil); !errors.As(err, &ge) {
		t.Fatalf("/etc 应当拒绝：%v", err)
	}
	if err := call(t, protocol.OpGet, protocol.GetRequest{Path: "/work/../etc/passwd"}, nil); !errors.As(err, &ge) {
		t.Fatalf("不规范路径应当拒绝：%v", err)
	}
	// 真写读需要 /tmp 下的路径：用临时目录里的子目录
	dir, err := os.MkdirTemp("/tmp", "tsagent-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	p := filepath.Join(dir, "a", "b.py")
	if err := call(t, protocol.OpPut, protocol.PutRequest{Path: p, Data: []byte("print(1)\n"), Mode: 0o755}, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("put 的文件：%v %v", info, err)
	}
	var g protocol.GetResult
	if err := call(t, protocol.OpGet, protocol.GetRequest{Path: p}, &g); err != nil || string(g.Data) != "print(1)\n" {
		t.Fatalf("get：%q %v", g.Data, err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := call(t, protocol.OpGet, protocol.GetRequest{Path: filepath.Join(dir, "link")}, nil); err == nil || !strings.Contains(err.Error(), "打开") {
		t.Fatalf("符号链接应当拒绝：%v", err)
	}
}
