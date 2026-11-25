//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"tianshu/guest/protocol"
)

// 布局对应 Linux 的 struct sockaddr_vm（linux/vm_sockets.h）。
type vmAddr struct {
	family uint16
	_      uint16
	port   uint32
	cid    uint32
	_      [4]byte
}

func serve(version string) error {
	var hello bytes.Buffer
	if err := protocol.WriteHello(&hello, version); err != nil {
		return err
	}
	const afVsock = 40
	fd, err := syscall.Socket(afVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("tsagent: 创建 vsock: %w", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	addr := vmAddr{family: afVsock, port: protocol.Port, cid: ^uint32(0)}
	if _, _, e := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&addr)), unsafe.Sizeof(addr)); e != 0 {
		return fmt.Errorf("tsagent: 绑定 vsock: %w", e)
	}
	if err := syscall.Listen(fd, 8); err != nil {
		return fmt.Errorf("tsagent: 监听 vsock: %w", err)
	}
	for {
		var peer vmAddr
		size := uint32(unsafe.Sizeof(peer))
		conn, _, e := syscall.Syscall6(syscall.SYS_ACCEPT4, uintptr(fd), uintptr(unsafe.Pointer(&peer)), uintptr(unsafe.Pointer(&size)), syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0, 0)
		if e == syscall.EINTR || e == syscall.ECONNABORTED {
			continue
		}
		if e != 0 {
			return fmt.Errorf("tsagent: 接受 vsock 连接: %w", e)
		}
		f := os.NewFile(conn, "vsock")
		var sendErr error
		if size == uint32(unsafe.Sizeof(peer)) && peer.family == afVsock && peer.cid == 2 { // VMADDR_CID_HOST
			sendErr = f.SetDeadline(time.Now().Add(5 * time.Second))
			if sendErr == nil {
				_, sendErr = f.Write(hello.Bytes())
			}
			if sendErr == nil {
				sendErr = serveReadFile(f, f, "/work/repo")
			}
		}
		if err := errors.Join(sendErr, f.Close()); err != nil {
			fmt.Fprintf(os.Stderr, "tsagent: 结束 vsock 请求: %v\n", err)
		}
	}
}
