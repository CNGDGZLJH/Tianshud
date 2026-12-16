package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// 场景二 Analyst 的受限执行（issue #7 第一块）。和 tester 的 test 同一套 bwrap 外壳，
// 区别是：任务目录里放的是数据文件，整个目录只读挂成 /work/repo，不认场景一的包目录（swePackages）。
const (
	analystTimeout  = 20 * time.Second
	analystMaxOut   = 1 << 20  // 标准输出加标准错误的上限，超出部分截掉
	analystMaxBytes = 64 << 20 // 任务目录里数据文件的总大小上限
	analystMaxFiles = 256
	analystMemMax   = "1073741824" // 地址空间上限 1 GiB，和 analyst 能力表的 mem_max 一致
	analystFileMax  = "16777216"   // 单个写出文件 16 MiB（只有 /tmp 可写）
)

// cappedBuffer 只保留前 max 个字节，之后的写入丢弃但不报错，免得子进程被 SIGPIPE 打断。
type cappedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room < len(p) {
		b.truncated = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

// checkDataDir 确认任务目录里只有普通数据文件：没有隐藏文件（.git、.env）、符号链接、
// 硬链接和设备文件，文件数和总大小有上限。
func checkDataDir(dir string) error {
	files, total := 0, int64(0)
	return filepath.WalkDir(dir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if strings.HasPrefix(entry.Name(), ".") {
			return ErrInputNotAssigned
		}
		if info.IsDir() {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok || st.Nlink != 1 {
			return ErrInputNotAssigned
		}
		files++
		total += info.Size()
		if files > analystMaxFiles || total > analystMaxBytes {
			return ErrInputNotAssigned
		}
		return nil
	})
}

// runAnalyst 在 bwrap 里执行 analyst 的 read_file 或 analyze：新的用户、挂载、PID、网络、
// IPC、UTS 命名空间，去掉全部能力，清空环境；任务目录只读，/tmp 是私有 tmpfs，没有网络。
// analyze 用 prlimit 再限地址空间、CPU 时间和写出文件大小，整体 20 秒超时，输出最多 1 MiB。
func runAnalyst(ctx context.Context, dir string, s Spec) (Result, error) {
	if len(s.Cmd) != 2 {
		return Result{}, ErrInputNotAssigned
	}
	if err := checkDataDir(dir); err != nil {
		return Result{}, err
	}
	var argv []string
	stdin := ""
	switch s.Cmd[0] {
	case "read_file":
		argv = []string{"head", "-c", "1048576", "--", s.Cmd[1]}
	case "analyze":
		argv = []string{"prlimit", "--as=" + analystMemMax, "--cpu=20", "--fsize=" + analystFileMax, "--nofile=64", "--",
			"python3", "-I", "-B", "-"}
		stdin = s.Cmd[1]
	default:
		return Result{}, ErrInputNotAssigned
	}
	args := []string{"--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/lib", "/lib",
		"--symlink", "usr/bin", "/bin", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
		"--dir", "/work", "--ro-bind", dir, "/work/repo", "--chdir", "/work/repo",
		"--setenv", "PATH", "/usr/bin", "--setenv", "HOME", "/tmp", "--setenv", "LANG", "C.UTF-8",
		"--remount-ro", "/", "--seccomp", "3", "--"} // seccomp 和通用 bash 同一份（表 5.2，12.16 补审补上）
	args = append(args, argv...)
	ctx, cancel := context.WithTimeout(ctx, analystTimeout)
	defer cancel()
	filter, err := seccompFile()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = filter.Close() }()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.ExtraFiles = []*os.File{filter}
	cmd.Stdin = strings.NewReader(stdin)
	out := &cappedBuffer{max: analystMaxOut}
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	err = cmd.Run()
	res := Result{Stdout: out.buf.Bytes(), Duration: time.Since(start)}
	if out.truncated {
		res.Stdout = append(res.Stdout, []byte("\n[输出超过 1 MiB，已截断]\n")...)
	}
	if ctx.Err() != nil {
		res.TimedOut = true
		return res, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		// 脚本跑完但退出码非零（语法错误、异常），或 read_file 的文件不存在：和 !51 的工具非零退出一样，
		// 输出照样交回去，模型要看报错才能改。12.10 真模型复验时 analyze 这里报 500，Analyst 看不到报错，
		// 原样重试到步数用完；12.11 查 E2 的 token 差时发现 read_file 读错路径也只回「工具执行失败」，
		// B0 却带着原因，两边不对等（docs/notes/2026-12-11-E2-token差.md）。
		res.ExitCode = exit.ExitCode()
		res.Stdout = append(res.Stdout, fmt.Sprintf("\n[退出码 %d]\n", res.ExitCode)...) // 和通用 bash 一样
		return res, nil
	}
	if err != nil {
		if cmd.ProcessState != nil {
			res.ExitCode = cmd.ProcessState.ExitCode()
		}
		return res, fmt.Errorf("sandbox: analyst %s: %w: %s", s.Cmd[0], err, out.buf.String())
	}
	return res, nil
}
