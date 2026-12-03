package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"tianshu/internal/acb"
)

// EnableExitRecords 让 Agent 的父进程在 daemon 停机时仍能回收退出码。
func (m *Manager) EnableExitRecords(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(abs, 0700); err != nil {
		return err
	}
	m.exitDir = abs
	return nil
}
func (m *Manager) exitPath(id string, generation int) string {
	return filepath.Join(m.exitDir, fmt.Sprintf("%s.%d", id, generation))
}
func (m *Manager) agentCommand(id string, generation int, argv []string) (*exec.Cmd, error) {
	if m.exitDir == "" {
		return exec.Command(argv[0], argv[1:]...), nil
	}
	path := m.exitPath(id, generation)
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("退出记录已存在 %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// 命令参数逐个传给子进程，shell 只负责 wait 和原子发布结果。
	const reap = `record=$1; shift; "$@"; rc=$?; umask 077; printf '%s\n' "$rc" > "$record.tmp" && /usr/bin/mv -f -- "$record.tmp" "$record"; exit "$rc"`
	return exec.Command("/bin/sh", append([]string{"-c", reap, "tianshu-agent", path}, argv...)...), nil
}
func (m *Manager) recordedExit(a *acb.ACB) (int, string) {
	if m.exitDir != "" {
		data, err := os.ReadFile(m.exitPath(a.ID, a.Restarts))
		if err == nil {
			n, e := strconv.Atoi(strings.TrimSpace(string(data)))
			if e == nil && n >= 0 && n <= 255 {
				if n == 0 {
					return n, "done"
				}
				return n, "crash"
			}
		}
	}
	return -1, "unknown"
}
