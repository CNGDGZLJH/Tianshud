package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tianshu/guest/protocol"
)

func TestGuestVersion(t *testing.T) {
	for _, tc := range []struct{ name, response, version string }{
		{"连续两帧", "OK 1073741824\nTSAGENT/1 build-42\n", "build-42"},
		{"连接被拒", "ERR\n", ""},
		{"错误端口", "OK unexpected\nTSAGENT/1 build-42\n", ""},
		{"过长的确认", strings.Repeat("X", 300) + "\n", ""},
		{"错误协议", "OK 123\nTSAGENT/9 build-42\n", ""},
		{"代理未响应", "OK 123\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "v.sock")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			done := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err == nil {
					defer func() { _ = conn.Close() }()
					var line string
					line, err = bufio.NewReader(conn).ReadString('\n')
					if err == nil && line != fmt.Sprintf("CONNECT %d\n", protocol.Port) {
						err = fmt.Errorf("错误的 CONNECT 帧 %q", line)
					}
					if err == nil {
						_, err = fmt.Fprint(conn, tc.response)
					}
				}
				done <- err
			}()
			v, err := GuestVersion(context.Background(), socket)
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			if v != tc.version || (err == nil) != (tc.version != "") {
				t.Fatalf("版本 %q，错误 %v", v, err)
			}
		})
	}
}

func TestGuestVersionCancellation(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "v.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := GuestVersion(ctx, socket)
		done <- err
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("未保留取消原因：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消后握手仍在等待")
	}
}
