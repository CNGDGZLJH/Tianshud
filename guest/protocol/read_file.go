package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

const (
	MaxFileBytes = 1 << 20
	maxPathBytes = 4096
	readFile     = 1
	fileOK       = 0
	fileFailed   = 1
)

var ErrReadFile = errors.New("tsagent: guest 无法读取该输入文件")

// 每个连接处理一个请求。帧头为类型和四字节网络序长度，正文保留原始字节。
func writeFrame(w io.Writer, kind byte, data []byte) error {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
	if _, err := w.Write(header[:]); err != nil {
		return fmt.Errorf("tsagent: 写入帧头: %w", err)
	}
	if len(data) > 0 {
		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("tsagent: 写入帧正文: %w", err)
		}
	}
	return nil
}

func readFrame(r io.Reader, kind byte, limit uint32) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header[1:])
	if kind == fileOK && header[0] == fileFailed && n == 0 {
		return nil, ErrReadFile
	}
	if header[0] != kind || n > limit {
		return nil, fmt.Errorf("tsagent: 帧类型 %d 或长度 %d 不符合约定", header[0], n)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("tsagent: 读取帧正文: %w", err)
	}
	return data, nil
}

func validPath(name string) bool {
	return len(name) <= maxPathBytes && fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\\x00")
}

func WriteReadFile(w io.Writer, name string) error {
	if !validPath(name) {
		return errors.New("tsagent: 需要工作区内的规范相对路径")
	}
	return writeFrame(w, readFile, []byte(name))
}

func ReadFileRequest(r io.Reader) (string, error) {
	data, err := readFrame(r, readFile, maxPathBytes)
	if err != nil {
		return "", err
	}
	name := string(data)
	if !validPath(name) {
		return "", errors.New("tsagent: 非法 read_file 路径")
	}
	return name, nil
}

func WriteFileReply(w io.Writer, data []byte) error {
	if len(data) > MaxFileBytes {
		return errors.New("tsagent: 文件超过读取上限")
	}
	return writeFrame(w, fileOK, data)
}

func WriteFileFailure(w io.Writer) error { return writeFrame(w, fileFailed, nil) }

func ReadFileReply(r io.Reader) ([]byte, error) {
	return readFrame(r, fileOK, MaxFileBytes)
}
