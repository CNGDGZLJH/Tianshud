package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

// 运行时派生的 Agent（场景里的 Agent 全是）在 tianshud 启动时还不存在，拿不到 -tool-input 分配（issue #8）。
// 这样的 Agent 改从自己的任务工作目录取只读输入：工作目录记在服务端的 ACB 里，只有本机 root 操作员
// 提交任务时能指定，子 Agent 继承父 Agent 的工作目录，请求方没有改写它的入口。
// 逻辑路径 name 对应 <工作目录>/name，即能力表里的 /work/repo/name。

const (
	maxWorkdirFiles   = 4096  // 一次搜索最多列出的文件数
	maxWorkdirEntries = 16384 // 一次搜索最多访问的目录项数
	maxWorkdirDepth   = 16
)

// 逐层打开，不跟随任何符号链接，不越出工作目录，不跨文件系统。
const resolveBeneath = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV

func openBeneath(dir *os.File, name string, flags int) (*os.File, error) {
	how := &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW), Resolve: resolveBeneath}
	fd, err := unix.Openat2(int(dir.Fd()), name, how)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// openWorkdir 打开 Agent 的工作目录。目录本身不能是符号链接，必须归 tianshud 的有效用户所有，
// 组和其他用户不可写，否则视为没有分配输入。
func (r ReadFileRunner) openWorkdir(agent string) (*os.File, error) {
	if r.Workdir == nil {
		return nil, ErrInputNotAssigned
	}
	d, err := r.Workdir(agent)
	if err != nil {
		return nil, fmt.Errorf("sandbox: 查 Agent 工作目录: %w", err)
	}
	if d == "" || !filepath.IsAbs(d) {
		return nil, ErrInputNotAssigned
	}
	f, err := os.OpenFile(d, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: 打开工作目录: %v", ErrInputNotAssigned, err)
	}
	info, err := f.Stat()
	st, ok := info.Sys().(*syscall.Stat_t)
	if err != nil || !ok || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || st.Uid != uint32(os.Geteuid()) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: 工作目录的属主或权限不可信", ErrInputNotAssigned)
	}
	return f, nil
}

// workdirInput 在工作目录下打开一个逻辑路径，只接受单链接的普通文件。调用方负责关闭。
func (r ReadFileRunner) workdirInput(agent, name string) (*os.File, error) {
	dir, err := r.openWorkdir(agent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	f, err := openBeneath(dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInputNotAssigned, err)
	}
	info, err := f.Stat()
	st, ok := info.Sys().(*syscall.Stat_t)
	if err != nil || !ok || !info.Mode().IsRegular() || st.Nlink != 1 {
		_ = f.Close()
		return nil, fmt.Errorf("%w: 只能读工作目录里单链接的普通文件", ErrInputNotAssigned)
	}
	return f, nil
}

// inputNames 列出 Agent 可见的逻辑路径（已排序）。有 -tool-input 分配的 Agent 只看分配表；
// 否则遍历工作目录，跳过符号链接和特殊文件，按能力表剪掉不可读的目录（如 .git）。
func (r ReadFileRunner) inputNames(ctx context.Context, s Spec) ([]string, error) {
	if assigned := r.Inputs[s.Agent]; assigned != nil || r.Workdir == nil {
		return slices.Sorted(maps.Keys(assigned)), nil
	}
	root, err := r.openWorkdir(s.Agent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var names []string
	visited := 0
	var walk func(dir *os.File, prefix string, depth int) error
	walk = func(dir *os.File, prefix string, depth int) error {
		entries, err := dir.ReadDir(-1)
		if err != nil {
			return fmt.Errorf("sandbox: 列工作目录: %w", err)
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if visited++; visited > maxWorkdirEntries {
				return fmt.Errorf("sandbox: 工作目录的条目超过 %d 个", maxWorkdirEntries)
			}
			name := e.Name()
			if prefix != "" {
				name = prefix + "/" + name
			}
			if !fs.ValidPath(name) || !r.CanRead(s.Policy, name) {
				continue
			}
			switch {
			case e.Type().IsRegular():
				if names = append(names, name); len(names) > maxWorkdirFiles {
					return fmt.Errorf("sandbox: 工作目录的文件超过 %d 个", maxWorkdirFiles)
				}
			case e.IsDir() && depth < maxWorkdirDepth:
				sub, err := openBeneath(dir, e.Name(), unix.O_RDONLY|unix.O_DIRECTORY)
				if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOENT) {
					continue // 遍历期间被换成链接、挂载点或已删除，跳过
				}
				if err != nil {
					return fmt.Errorf("sandbox: 打开工作目录的子目录: %w", err)
				}
				err = walk(sub, name, depth+1)
				_ = sub.Close()
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}
