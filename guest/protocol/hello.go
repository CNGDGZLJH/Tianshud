// Package protocol 定义宿主机与 tsagent 之间的就绪握手和工具请求。
package protocol

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

const Port = 10789
const prefix = "TSAGENT/1 "
const maxVersion = 128

func validVersion(v string) bool {
	return len(v) > 0 && len(v) <= maxVersion && strings.IndexFunc(v, func(r rune) bool {
		return r < '!' || r > '~'
	}) < 0
}

func WriteHello(w io.Writer, v string) error {
	if !validVersion(v) {
		return fmt.Errorf("tsagent: 无效的构建版本")
	}
	if _, err := io.WriteString(w, prefix+v+"\n"); err != nil {
		return fmt.Errorf("tsagent: 发送版本: %w", err)
	}
	return nil
}

func ReadHello(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, int64(len(prefix)+maxVersion+1))).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("tsagent: 读取问候帧: %w", err)
	}
	v, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix)
	if !ok || !validVersion(v) {
		return "", fmt.Errorf("tsagent: 无效的协议标识或构建版本")
	}
	return v, nil
}
