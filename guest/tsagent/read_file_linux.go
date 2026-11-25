package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"tianshu/guest/protocol"
)

func serveReadFile(r io.Reader, w io.Writer, root string) error {
	name, err := protocol.ReadFileRequest(r)
	if err == io.EOF { // 旧宿主只读取问候帧。
		return nil
	}
	if err != nil {
		return fmt.Errorf("解析工具请求: %w", err)
	}
	data, err := readInput(root, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tsagent: 读取 %q 失败: %v\n", name, err)
		return protocol.WriteFileFailure(w)
	}
	return protocol.WriteFileReply(w, data)
}

// 根目录由制镜方提供；每一层都相对已打开的目录查找，并拒绝符号链接。
func readInput(root, name string) ([]byte, error) {
	const flags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK | syscall.O_NOCTTY
	fd, err := syscall.Open(root, flags|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, fmt.Errorf("打开输入根目录: %w", err)
	}
	remaining := name
	for {
		part, rest, more := strings.Cut(remaining, "/")
		openFlags := flags
		if more {
			openFlags |= syscall.O_DIRECTORY
		}
		next, err := syscall.Openat(fd, part, openFlags, 0)
		_ = syscall.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("打开输入分量 %q: %w", part, err)
		}
		fd, remaining = next, rest
		if !more {
			break
		}
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("检查输入: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > protocol.MaxFileBytes {
		return nil, fmt.Errorf("输入须为不超过 %d 字节的普通文件", protocol.MaxFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, protocol.MaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取输入: %w", err)
	}
	if len(data) > protocol.MaxFileBytes {
		return nil, fmt.Errorf("输入在读取期间超过上限")
	}
	return data, nil
}
