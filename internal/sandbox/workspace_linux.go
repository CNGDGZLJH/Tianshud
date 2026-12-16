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
	"regexp"
	"strings"
	"syscall"
	"time"
)

type WorkspaceRunner struct {
	Root   string
	Lookup func(string) (string, error)
	// CgroupRoot 是 Spec.Cgroup 的相对起点（tianshud 里是 /sys/fs/cgroup/tianshu）；空表示不支持放进 cgroup。
	CgroupRoot string
}

func (*WorkspaceRunner) Level() Level { return L1 }

// JoinsCgroup 声明这个执行器会把命令放进 Spec.Cgroup（观测按工具调用认领进程用）。
func (*WorkspaceRunner) JoinsCgroup() {}
func (r *WorkspaceRunner) repo(agent string) (string, error) {
	if r.Lookup == nil || r.Root == "" {
		return "", ErrInputNotAssigned
	}
	d, e := r.Lookup(agent)
	if e != nil {
		return "", e
	}
	root, _ := filepath.Abs(r.Root)
	ad, _ := filepath.Abs(d)
	rel, e := filepath.Rel(root, ad)
	if e != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.Base(ad) != "repo" || strings.Count(rel, string(filepath.Separator)) != 1 {
		return "", ErrInputNotAssigned
	}
	for _, p := range []string{root, filepath.Dir(ad), ad} {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil || resolved != p {
			return "", ErrInputNotAssigned
		}
		i, e := os.Stat(p)
		if e != nil || !i.IsDir() || i.Mode().Perm()&0022 != 0 {
			return "", ErrInputNotAssigned
		}
		if st, ok := i.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
			return "", ErrInputNotAssigned
		}
	}
	return ad, nil
}
func (r *WorkspaceRunner) Run(ctx context.Context, s Spec) (Result, error) {
	d, e := r.repo(s.Agent)
	if e != nil {
		return Result{}, e
	}
	if s.Level != L1 || s.Policy == "" || len(s.Cmd) == 0 {
		return Result{}, ErrInputNotAssigned
	}
	if s.Policy == "analyst" {
		return runAnalyst(ctx, d, s)
	}
	if s.Policy == "tester" && s.Cmd[0] != "test" && s.Cmd[0] != "read_file" {
		return Result{}, ErrInputNotAssigned
	}
	if s.Policy == "coder" && s.Cmd[0] == "test" {
		return Result{}, ErrInputNotAssigned
	}
	pkg := ""
	for _, p := range swePackages {
		if i, e := os.Stat(filepath.Join(d, p)); e == nil && i.IsDir() {
			pkg = p
			break
		}
	}
	if pkg == "" {
		return Result{}, ErrInputNotAssigned
	}
	source := filepath.Join(d, pkg)
	if err := filepath.WalkDir(source, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if strings.HasPrefix(entry.Name(), ".") || (!info.IsDir() && (!info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1)) {
			return ErrInputNotAssigned
		}
		return nil
	}); err != nil {
		return Result{}, err
	}
	var argv []string
	var stdin string
	writable := false
	switch s.Cmd[0] {
	case "read_file":
		if len(s.Cmd) != 2 {
			return Result{}, ErrInputNotAssigned
		}
		argv = []string{"head", "-c", "1048576", "--", s.Cmd[1]}
	case "grep":
		if len(s.Cmd) != 3 {
			return Result{}, ErrInputNotAssigned
		}
		argv = []string{"grep", "-rnF", "--include=*.py", "--", s.Cmd[2], s.Cmd[1]}
	case "list_dir":
		if len(s.Cmd) != 2 {
			return Result{}, ErrInputNotAssigned
		}
		argv = []string{"ls", "-1", "--", s.Cmd[1]}
	case "diff":
		if s.Policy != "coder" {
			return Result{}, ErrInputNotAssigned
		}
		argv = []string{"git", "-c", "safe.directory=/work/repo", "diff", "--no-ext-diff", "--no-textconv", "--", pkg}
	case "apply":
		if s.Policy != "coder" || len(s.Cmd) != 2 {
			return Result{}, ErrInputNotAssigned
		}
		if !validPatch(s.Cmd[1], pkg) {
			return Result{}, ErrInputNotAssigned
		}
		argv = []string{"git", "apply", "--", "-"}
		stdin = s.Cmd[1]
		writable = true
	case "test":
		if s.Policy != "tester" || len(s.Cmd) != 2 {
			return Result{}, ErrInputNotAssigned
		}
		// 和 analyst 的 analyze 一样再用 prlimit 限地址空间、CPU 时间、写出文件和打开文件数（12.16 补审：
		// 以前 tester 的脚本只有 10 秒超时，没加 eBPF 时也不在任何带上限的 cgroup 里）
		argv = []string{"prlimit", "--as=" + analystMemMax, "--cpu=10", "--fsize=" + analystFileMax, "--nofile=256", "--",
			"python3", "-B", "-s", "-"}
		stdin = s.Cmd[1]
	default:
		return Result{}, ErrInputNotAssigned
	}
	args := []string{"--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv", "--ro-bind", "/usr", "/usr", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/lib", "/lib", "--symlink", "usr/bin", "/bin", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", "/work", "--dir", "/work/repo", "--chdir", "/work/repo"}
	mount := "--ro-bind"
	if writable {
		mount = "--bind"
	}
	args = append(args, mount, source, "/work/repo/"+pkg)
	if s.Cmd[0] == "diff" {
		args = append(args, "--ro-bind", filepath.Join(d, ".git"), "/work/repo/.git")
	}
	// seccomp 名单和通用 bash 同一份（表 5.2），fd 3 见下面的 ExtraFiles（12.16 补审：白名单命令以前没加）
	args = append(args, "--setenv", "PATH", "/usr/bin", "--remount-ro", "/", "--seccomp", "3", "--")
	args = append(args, argv...)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	filter, err := seccompFile()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = filter.Close() }()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.ExtraFiles = []*os.File{filter}
	if s.Cgroup != "" && r.CgroupRoot != "" {
		cg, err := openCgroupDir(r.CgroupRoot, s.Cgroup)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = cg.Close() }()
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cg.Fd())}
	}
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	e = cmd.Run()
	if ctx.Err() != nil {
		return Result{TimedOut: true}, ctx.Err()
	}
	var exit *exec.ExitError
	switch {
	case e == nil:
	case s.Cmd[0] == "grep" && errors.As(e, &exit) && exit.ExitCode() == 1:
		// grep 没有匹配，不算失败
	case (s.Cmd[0] == "read_file" || s.Cmd[0] == "list_dir" || s.Cmd[0] == "grep") && errors.As(e, &exit) && exit.ExitCode() > 0:
		// 文件不存在、是目录：head、ls、grep 的报错交回给模型（和 analyst、B0 一样），不当成执行器故障。
		// grep 退出码 1（没有匹配）上面已经按成功处理；这里是 2（路径不存在等）。12.16 E2：Planner grep 一个不存在的路径，
		// 拿到的只有「工具执行失败」，同一条调用原样重发，护栏让它退出、重启三次后放弃，场景一天枢各档一律失败
		return Result{ExitCode: exit.ExitCode(), Stdout: append(out.Bytes(), fmt.Sprintf("\n[退出码 %d]\n", exit.ExitCode())...)}, nil
	case (s.Cmd[0] == "test" || s.Cmd[0] == "apply") && errors.As(e, &exit) && exit.ExitCode() > 0:
		// 测试没过、补丁打不上：输出对模型有用，按非零退出码返回（被信号杀死的仍算执行失败）
		return Result{ExitCode: exit.ExitCode(), Stdout: out.Bytes()}, nil
	default:
		return Result{}, fmt.Errorf("sandbox: workspace %s: %w: %s", s.Cmd[0], e, out.String())
	}
	return Result{Stdout: out.Bytes()}, nil
}

var _ Runner = (*WorkspaceRunner)(nil)

// swePackages 是场景一三个仓库的包目录（scenarios/swe/repos）。12.10 之前漏了 inflection，
// 它的 3 个任务在 M1 执行器下一律被拒（附录 B.2 要求场景一 20 个以上任务都能跑完）。
var swePackages = []string{"humanize", "toolz", "inflection"}

var sourceFile = regexp.MustCompile(`^(humanize|toolz|inflection)/[a-zA-Z0-9_]+\.py$`)

func validPatch(patch, pkg string) bool {
	lines := strings.Split(patch, "\n")
	if len(lines) < 4 {
		return false
	}
	path, ok := strings.CutPrefix(lines[0], "--- a/")
	if !ok || !sourceFile.MatchString(path) || !strings.HasPrefix(path, pkg+"/") || lines[1] != "+++ b/"+path || !strings.HasPrefix(lines[2], "@@ ") {
		return false
	}
	for _, line := range lines[3:] {
		if line != "" && !strings.HasPrefix(line, "@@ ") && !strings.ContainsRune(" +-", rune(line[0])) {
			return false
		}
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			return false
		}
	}
	return true
}

// openCgroupDir 打开 root 下的相对 cgroup 目录，给 clone 时直接进组用（不跟符号链接、不许 ..）。
func openCgroupDir(root, rel string) (*os.File, error) {
	if !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("sandbox: cgroup 路径 %q 无效", rel)
	}
	f, err := os.OpenFile(filepath.Join(root, rel), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("sandbox: 打开工具调用的 cgroup: %w", err)
	}
	return f, nil
}
