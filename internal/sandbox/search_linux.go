package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 搜索与 read_file 共用已固定的文件句柄，不重新解析宿主路径。
func (r ReadFileRunner) search(ctx context.Context, s Spec) (Result, error) {
	grep := s.Cmd[0] == "grep"
	if s.Level != L1 || s.Agent == "" || s.Policy == "" || r.CanRead == nil ||
		s.Dir != "" || len(s.Env) != 0 || s.Cgroup != "" || s.Timeout < 0 ||
		(grep && (len(s.Cmd) != 3 || s.Cmd[2] == "")) || (!grep && len(s.Cmd) != 2) {
		return Result{}, fmt.Errorf("sandbox: 无效的只读搜索请求")
	}
	timeout := 5 * time.Second
	if s.Timeout > 0 && s.Timeout < timeout {
		timeout = s.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out bytes.Buffer
	entries := make(map[string]bool)
	dir := s.Cmd[1]
	found := false
	scanned := 0
	names, err := r.inputNames(ctx, s)
	if err != nil {
		return Result{TimedOut: errors.Is(err, context.DeadlineExceeded)}, err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return Result{TimedOut: err == context.DeadlineExceeded}, err
		}
		if !r.CanRead(s.Policy, name) {
			continue
		}
		rel := name
		if dir != "." {
			var ok bool
			rel, ok = strings.CutPrefix(name, dir+"/")
			if !ok && (!grep || name != dir) {
				continue
			}
		}
		found = true
		if !grep {
			first, _, sub := strings.Cut(rel, "/")
			if sub {
				first += "/"
			}
			if !entries[first] {
				entries[first] = true
				fmt.Fprintln(&out, first)
			}
		} else if strings.HasSuffix(name, ".py") {
			read := s
			read.Cmd = []string{"read_file", name}
			res, err := r.Run(ctx, read)
			if err != nil || res.TimedOut {
				return res, err
			}
			scanned += len(res.Stdout)
			if scanned > 16*maxReadBytes {
				return Result{}, fmt.Errorf("sandbox: 搜索输入超过上限")
			}
			line := 0
			for b := range bytes.Lines(res.Stdout) {
				line++
				if bytes.Contains(b, []byte(s.Cmd[2])) {
					fmt.Fprintf(&out, "%s:%d:%s\n", name, line, bytes.TrimSuffix(b, []byte{'\n'}))
					if out.Len() > maxReadBytes {
						return Result{}, fmt.Errorf("sandbox: 搜索输出超过上限")
					}
				}
			}
		}
		if out.Len() > maxReadBytes {
			return Result{}, fmt.Errorf("sandbox: 搜索输出超过上限")
		}
	}
	if !found {
		return Result{}, ErrInputNotAssigned
	}
	return Result{Stdout: out.Bytes()}, nil
}
