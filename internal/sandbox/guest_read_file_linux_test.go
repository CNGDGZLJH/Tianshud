package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"tianshu/guest/protocol"
)

func TestGuestReadFileRejectsSpec(t *testing.T) {
	r := GuestReadFileRunner{Sockets: map[string]string{"a": filepath.Join(t.TempDir(), "absent")}}
	for _, s := range []Spec{
		{Level: L1, Policy: "coder", Agent: "a", Cmd: []string{"read_file", "f"}},
		{Level: L3, Policy: "coder", Agent: "a", Cmd: []string{"bash"}},
		{Level: L3, Policy: "coder", Agent: "a", Cmd: []string{"read_file", "f"}, Env: []string{"A=B"}},
		{Level: L3, Policy: "coder", Agent: "unassigned", Cmd: []string{"read_file", "f"}},
	} {
		var dialErr *net.OpError
		if _, err := r.Run(context.Background(), s); err == nil || errors.As(err, &dialErr) {
			t.Fatalf("无效请求应在连接前拒绝：%+v, %v", s, err)
		}
	}
}

func TestGuestReadFileInterruptedReply(t *testing.T) {
	for _, mode := range []string{"超时", "取消", "截断"} {
		t.Run(mode, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "v.sock")
			ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			if err := ln.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var res Result
			var callErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				r := GuestReadFileRunner{Sockets: map[string]string{"a": socket}}
				s := Spec{Level: L3, Agent: "a", Policy: "coder", Cmd: []string{"read_file", "src/f"}, Timeout: 500 * time.Millisecond}
				res, callErr = r.Run(ctx, s)
			}()
			c, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(c)
			if _, err := reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprint(c, "OK 123\nTSAGENT/1 dev\n"); err != nil {
				t.Fatal(err)
			}
			if name, err := protocol.ReadFileRequest(reader); err != nil || name != "src/f" {
				t.Fatalf("请求 %q, %v", name, err)
			}
			if _, err := c.Write([]byte{0, 0, 0, 0, 2, 42}); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "截断":
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
			case "取消":
				cancel()
			}
			if mode != "截断" {
				if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
					t.Fatalf("未观察到宿主断开连接：%v", err)
				}
			}
			<-done
			if len(res.Stdout) != 0 || res.TimedOut != (mode == "超时") {
				t.Fatalf("意外的部分结果 %+v", res)
			}
			switch mode {
			case "超时":
				if callErr != nil || res.ExitCode != -1 {
					t.Fatalf("超时结果 %+v, %v", res, callErr)
				}
			case "取消":
				if !errors.Is(callErr, context.Canceled) {
					t.Fatalf("取消原因 %v", callErr)
				}
			case "截断":
				if !errors.Is(callErr, io.ErrUnexpectedEOF) {
					t.Fatalf("截断原因 %v", callErr)
				}
			}
		})
	}
}
