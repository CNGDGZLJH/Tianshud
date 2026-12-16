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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

// BashRunner 是通用 bash 的 L1 受限执行器（规划书 5.2 节，issue #7 第 2 块）。
//
// 每次调用在 bwrap 里起一个新的挂载、PID、网络、IPC、UTS 命名空间（网络里只有回环网卡），
// 去掉全部能力、清空环境变量，加载 seccomp 黑名单；只挂系统的 /usr 和这个 Agent 的工作目录
// （挂在 /work/repo），宿主的家目录、/root、/etc、守护进程的 socket 都看不见。
// 配了 CgroupParent 时，每次调用单独建一个工具 cgroup，限制内存和进程数，结束后读 OOM 次数并回收。
// 配了 CgroupRoot 且 Spec.Cgroup 非空时（tianshud 接上 eBPF，给这次调用建了受管的 cgroup），
// 直接用这次调用的 cgroup 当工具 cgroup，同样限内存和进程数：eBPF 按 cgroup 认进程，
// bash 的进程不在受管 cgroup 里，LSM 就拦不到它，任务树也挂不上它。
//
// Spec.Cmd 是 ["bash", 命令, "ro"|"rw"]，由 policy.BuildBash 按能力表构造；其他形式的命令
// （M1 白名单、只读工具）交给 Next。
//
// openEuler 24.03 的内核没有启用 Landlock（docs/env.md），所以文件边界靠“只挂需要的目录”，
// 不是代码 5.1 里的 Landlock；这一点在设计文档里如实写。
type BashRunner struct {
	Root         string                       // 工作目录必须在它下面（m1_workroot）
	Lookup       func(string) (string, error) // Agent → ACB 里的工作目录
	SnapshotRoot string                       // 执行前快照放在这里，每个 Agent 一个子目录；空表示不支持快照
	CgroupParent string                       // 工具 cgroup 的父目录，例如 /sys/fs/cgroup/tianshu/tools；空表示不建
	CgroupRoot   string                       // Spec.Cgroup 的相对起点（tianshud 里是 /sys/fs/cgroup/tianshu）；空表示不用 Spec.Cgroup
	MemMax       int64                        // 每次调用的内存上限（字节），默认 1 GiB
	PidsMax      int                          // 每次调用的进程数上限，默认 256
	Timeout      time.Duration                // 默认 60 秒；Spec.Timeout 更小时用 Spec 的
	OutputMax    int                          // 标准输出和标准错误合起来的上限，默认 1 MiB
	Keep         int                          // 每个 Agent 保留几份快照，默认 3
	Record       func(BashRecord)             // 每次执行的记录（审计、实验用），可以为空
	Next         Runner                       // 其他命令交给它

	seq    atomic.Uint64
	locks  sync.Map // Agent → *sync.Mutex：同一个 Agent 的调用串行，避免快照和执行交错
	wlocks sync.Map // 工作目录 → *sync.RWMutex：同一任务的几个 Agent 共用工作目录（Coder 和 Tester），
	// 打检查点、判定、回滚期间不能有别的 Agent 在里面执行，否则快照不一致，回滚时把目录换走，
	// 别人正在写的那份随旧目录一起删掉（12.16 补审）。普通执行之间照旧并行。
}

// BashRecord 是一次通用 bash 执行的记录。命令原文不记，只记长度，和工具审计的口径一致。
type BashRecord struct {
	Time       time.Time `json:"time"`
	Agent      string    `json:"agent"`
	Role       string    `json:"role"`
	CmdBytes   int       `json:"cmd_bytes"`
	Writable   bool      `json:"writable"`
	ExitCode   int       `json:"exit_code"`
	TimedOut   bool      `json:"timed_out"`
	OOMKills   int64     `json:"oom_kills"`
	Truncated  bool      `json:"truncated"`
	Snapshot   string    `json:"snapshot,omitempty"`
	RolledBack bool      `json:"rolled_back"`
	DurationMs int64     `json:"duration_ms"`
	Error      string    `json:"error,omitempty"`
}

const (
	defaultBashTimeout = 60 * time.Second
	maxBashTimeout     = 10 * time.Minute
	defaultOutputMax   = 1 << 20
	defaultMemMax      = 1 << 30
	defaultPidsMax     = 256
)

func (*BashRunner) Level() Level { return L1 }

// DirCheckpoint 表明执行前快照是 L1 的目录副本（规划书定义 5.1），供 policy.Executor 识别。
func (*BashRunner) DirCheckpoint() {}

func (r *BashRunner) Run(ctx context.Context, s Spec) (Result, error) {
	if !isBash(s) {
		defer r.shareWorkdir(s.Agent)()
		return r.next(ctx, s)
	}
	unlock := r.lock(s.Agent)
	defer unlock()
	defer r.shareWorkdir(s.Agent)()
	return r.run(ctx, s, "")
}

// RunWithSnapshot 先把工作目录复制一份，再执行；执行后发现大面积删除（见 destructive）就自动回滚，
// 并在输出末尾告诉 Agent“操作被回滚”。M1 白名单命令同样先打快照再交给 Next。
func (r *BashRunner) RunWithSnapshot(ctx context.Context, s Spec) (Result, error) {
	if r.SnapshotRoot == "" {
		return Result{}, fmt.Errorf("sandbox: 未配置 L1 快照目录")
	}
	unlock := r.lock(s.Agent)
	defer unlock()
	work, err := r.workdir(s.Agent)
	if err != nil {
		return Result{}, err
	}
	wl := r.workdirLock(work)
	wl.Lock()
	defer wl.Unlock()
	snap, err := r.checkpoint(s.Agent, work)
	if err != nil {
		return Result{}, err
	}
	hide := hiddenEntries(work, s.Hide, s.HidePaths) // 和 exec 里盖住的是同一批
	var res Result
	if isBash(s) {
		res, err = r.run(ctx, s, snap)
	} else {
		res, err = r.next(ctx, s)
	}
	res.SnapshotDir = snap
	if lost, total, bad := destructive(snap, work, hide); bad {
		if rbErr := r.restore(work, snap); rbErr != nil {
			return res, errors.Join(err, fmt.Errorf("sandbox: 回滚到执行前快照: %w", rbErr))
		}
		res.RolledBack = true
		res.Stdout = append(res.Stdout, fmt.Sprintf("\n[天枢] 这条命令删掉了工作目录 %d 个文件中的 %d 个，判定为破坏性操作，已回滚到执行前快照。\n", total, lost)...)
		r.emit(BashRecord{Time: time.Now(), Agent: s.Agent, Role: s.Policy, Snapshot: snap, RolledBack: true})
	}
	return res, err
}

// Rollback 把 Agent 的工作目录换回某份执行前快照（Result.SnapshotDir 给出的那份）。
func (r *BashRunner) Rollback(agent, snapshot string) error {
	unlock := r.lock(agent)
	defer unlock()
	work, err := r.workdir(agent)
	if err != nil {
		return err
	}
	if !r.ownsSnapshot(agent, snapshot) {
		return fmt.Errorf("sandbox: 快照 %s 不属于 %s", snapshot, agent)
	}
	wl := r.workdirLock(work)
	wl.Lock()
	defer wl.Unlock()
	return r.restore(work, snapshot)
}

func isBash(s Spec) bool { return len(s.Cmd) == 3 && s.Cmd[0] == "bash" }

func (r *BashRunner) next(ctx context.Context, s Spec) (Result, error) {
	if r.Next == nil {
		return Result{}, ErrInputNotAssigned
	}
	return r.Next.Run(ctx, s)
}

func (r *BashRunner) lock(agent string) func() {
	m, _ := r.locks.LoadOrStore(agent, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (r *BashRunner) workdirLock(work string) *sync.RWMutex {
	m, _ := r.wlocks.LoadOrStore(work, &sync.RWMutex{})
	return m.(*sync.RWMutex)
}

// shareWorkdir 在 Agent 的工作目录上取共享锁（查不到工作目录时不取，交给执行时报错），返回解锁函数。
func (r *BashRunner) shareWorkdir(agent string) func() {
	work, err := r.workdir(agent)
	if err != nil {
		return func() {}
	}
	wl := r.workdirLock(work)
	wl.RLock()
	return wl.RUnlock
}

func (r *BashRunner) emit(rec BashRecord) {
	if r.Record != nil {
		r.Record(rec)
	}
}

// workdir 取 ACB 里的工作目录，要求在 Root 下面、路径上没有符号链接、
// 目录属于守护进程自己且不能被组和其他人写。
func (r *BashRunner) workdir(agent string) (string, error) {
	if r.Lookup == nil || r.Root == "" || agent == "" {
		return "", ErrInputNotAssigned
	}
	d, err := r.Lookup(agent)
	if err != nil || d == "" || !filepath.IsAbs(d) {
		return "", ErrInputNotAssigned
	}
	root, err := filepath.Abs(r.Root)
	if err != nil {
		return "", ErrInputNotAssigned
	}
	d = filepath.Clean(d)
	rel, err := filepath.Rel(root, d)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", ErrInputNotAssigned
	}
	p := root
	for _, part := range append([]string{""}, strings.Split(rel, "/")...) {
		p = filepath.Join(p, part)
		i, err := os.Lstat(p)
		if err != nil || !i.IsDir() || i.Mode().Perm()&0o022 != 0 {
			return "", ErrInputNotAssigned
		}
		if st, ok := i.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
			return "", ErrInputNotAssigned
		}
	}
	return d, nil
}

func (r *BashRunner) run(ctx context.Context, s Spec, snap string) (Result, error) {
	start := time.Now()
	rec := BashRecord{Time: start, Agent: s.Agent, Role: s.Policy, Snapshot: snap}
	res, err := r.exec(ctx, s, &rec)
	rec.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		rec.Error = err.Error()
	}
	r.emit(rec)
	return res, err
}

func (r *BashRunner) exec(ctx context.Context, s Spec, rec *BashRecord) (Result, error) {
	if s.Level != L1 || s.Policy == "" || (s.Cmd[2] != "ro" && s.Cmd[2] != "rw") {
		return Result{}, fmt.Errorf("sandbox: 通用 bash 的请求无效")
	}
	work, err := r.workdir(s.Agent)
	if err != nil {
		return Result{}, err
	}
	rec.CmdBytes, rec.Writable = len(s.Cmd[1]), s.Cmd[2] == "rw"
	filter, err := seccompFile()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = filter.Close() }()

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultBashTimeout
	}
	if s.Timeout > 0 && s.Timeout < timeout {
		timeout = s.Timeout
	}
	timeout = min(timeout, maxBashTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := bwrapArgs(work, s.Cmd[2] == "rw", hiddenEntries(work, s.Hide, s.HidePaths))
	args = append(args, "--seccomp", "3", "--", "/usr/bin/bash", "-c", s.Cmd[1])
	cmd := exec.Command("/usr/bin/bwrap", args...)
	cmd.ExtraFiles = []*os.File{filter} // 成为子进程的 fd 3
	limit := r.OutputMax
	if limit <= 0 {
		limit = defaultOutputMax
	}
	out := &capped{max: limit}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}

	group, err := r.toolCgroup(s.Agent, s.Cgroup)
	if err != nil {
		return Result{}, err
	}
	if group != nil {
		defer group.remove()
		cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, group.fd()
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("sandbox: 启动 bwrap: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var werr error
	timedOut := false
	select {
	case werr = <-done:
	case <-ctx.Done():
		timedOut = true
		r.kill(cmd, group)
		werr = <-done
	}
	res := Result{Duration: time.Since(start), TimedOut: timedOut}
	if group != nil {
		group.kill()
		res.OOMKills = group.oomKills()
	}
	rec.TimedOut, rec.OOMKills, rec.Truncated = timedOut, res.OOMKills, out.truncated
	code := 0
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.As(werr, &ee):
		code = ee.ExitCode()
		if code < 0 {
			code = 128 + int(ee.Sys().(syscall.WaitStatus).Signal())
		}
	default:
		return res, fmt.Errorf("sandbox: 等待 bwrap: %w", werr)
	}
	rec.ExitCode = code
	if timedOut {
		res.ExitCode = -1
		return res, ctx.Err()
	}
	// 命令自己的非零退出是正常结果（比如测试没过），模型要看到输出才能改；
	// 和 !51 的约定一致：退出码放在 Result.ExitCode，tianshud 照样存段并在回复里带 exit_code；
	// 输出末尾也写一行退出码，模型直接能看到。
	res.ExitCode = code
	b := out.buf.Bytes()
	if out.truncated {
		for len(b) > 0 && !utf8.Valid(b[max(len(b)-4, 0):]) {
			b = b[:len(b)-1]
		}
		b = append(b, fmt.Sprintf("\n[天枢] 输出超过 %d 字节，后面的已截断。", limit)...)
	}
	if res.OOMKills > 0 {
		b = append(b, fmt.Sprintf("\n[天枢] 内存超过上限，被 OOM 杀掉 %d 次。", res.OOMKills)...)
	}
	res.Stdout = append(b, fmt.Sprintf("\n[退出码 %d]\n", code)...)
	return res, nil
}

func (r *BashRunner) kill(cmd *exec.Cmd, group *toolCgroup) {
	if group != nil {
		group.kill()
	}
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// maxHideWalk 是找要盖住的名字时最多看的目录项数，防止超大的工作目录拖慢每次 bash 调用。
const maxHideWalk = 200000

// hiddenEntries 算出工作目录里要盖住的相对路径（"." 表示整个工作目录）：names 在任意深度按名字匹配，
// paths 是宿主上的绝对路径，只取落在工作目录里的。已经盖住的目录下面不再列。
func hiddenEntries(work string, names, paths []string) []string {
	real := work
	if r, err := filepath.EvalSymlinks(work); err == nil {
		real = r
	}
	var out []string
	for _, p := range paths {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		for _, base := range []string{work, real} {
			if rel, err := filepath.Rel(p, base); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				return []string{"."} // 工作目录就在禁止的路径下面
			}
			if rel, err := filepath.Rel(base, p); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				if _, err := os.Lstat(filepath.Join(work, rel)); err == nil {
					out = append(out, rel)
				}
				break
			}
		}
	}
	if len(names) > 0 {
		seen := 0
		_ = filepath.WalkDir(work, func(p string, d fs.DirEntry, err error) error {
			if seen++; seen > maxHideWalk {
				return filepath.SkipAll
			}
			if err != nil || p == work || !slices.Contains(names, d.Name()) {
				return nil
			}
			rel, _ := filepath.Rel(work, p)
			out = append(out, rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		})
	}
	slices.Sort(out)
	out = slices.Compact(out)
	// 父目录已经盖住的，子路径不用再挂（bwrap 也挂不上去）
	kept := out[:0]
	for _, rel := range out {
		if len(kept) > 0 && strings.HasPrefix(rel, kept[len(kept)-1]+"/") {
			continue
		}
		kept = append(kept, rel)
	}
	return kept
}

// bwrapArgs 是 L1 的文件视图：只读的 /usr（含 lib、bin 的符号链接），新的 /proc、/dev、/tmp，
// 工作目录挂在 /work/repo。hide 是 hiddenEntries 算出的相对路径：目录换成只读的空 tmpfs，
// 文件换成 /dev/null。"." 表示整个工作目录都不让看。
func bwrapArgs(work string, writable bool, hide []string) []string {
	args := []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--ro-bind", "/usr", "/usr",
		"--symlink", "usr/lib64", "/lib64", "--symlink", "usr/lib", "/lib",
		"--symlink", "usr/bin", "/bin", "--symlink", "usr/sbin", "/sbin",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--dir", "/work",
	}
	mount := "--ro-bind"
	if writable {
		mount = "--bind"
	}
	args = append(args, mount, work, "/work/repo")
	for _, rel := range hide {
		p := filepath.Join(work, rel)
		dst := filepath.Join("/work/repo", rel)
		i, err := os.Lstat(p)
		switch {
		case err != nil:
		case i.IsDir():
			args = append(args, "--tmpfs", dst, "--remount-ro", dst)
		default:
			args = append(args, "--ro-bind", "/dev/null", dst)
		}
	}
	return append(args,
		"--chdir", "/work/repo",
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", "/tmp",
		"--setenv", "LANG", "C.UTF-8",
		"--setenv", "PYTHONDONTWRITEBYTECODE", "1",
		"--remount-ro", "/")
}

// capped 只留前 max 字节。
type capped struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room < len(p) {
		c.truncated = true
		c.buf.Write(p[:max(room, 0)])
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

// toolCgroup 是一次调用专用的 cgroup。
type toolCgroup struct {
	dir      string
	f        *os.File
	borrowed bool // 用的是 tianshud 给这次调用建的 cgroup：只杀进程，不删目录（tianshud 读完内核事件再删）
}

// JoinsCgroup 声明这个执行器会把命令放进 Spec.Cgroup（观测按工具调用认领进程、eBPF LSM 按它拦截）。
// 交给 Next 的命令（M1 白名单）由 WorkspaceRunner 放进去。
func (*BashRunner) JoinsCgroup() {}

// toolCgroup 建这次调用的工具 cgroup。call 是 Spec.Cgroup：非空且配了 CgroupRoot 时用这个已有的
// cgroup（由 tianshud 建好、交给 eBPF 受管，结束后也由它删），否则在 CgroupParent 下新建。
func (r *BashRunner) toolCgroup(agent, call string) (*toolCgroup, error) {
	var g *toolCgroup
	switch {
	case call != "" && r.CgroupRoot != "":
		if !filepath.IsLocal(call) {
			return nil, fmt.Errorf("sandbox: cgroup 路径 %q 无效", call)
		}
		dir := filepath.Join(r.CgroupRoot, call)
		if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "cgroup.subtree_control"), []byte("+memory +pids"), 0); err != nil {
			return nil, fmt.Errorf("sandbox: 给工具调用的 cgroup 开 memory、pids 控制器: %w", err)
		}
		g = &toolCgroup{dir: dir, borrowed: true}
	case r.CgroupParent != "":
		if err := os.MkdirAll(r.CgroupParent, 0o755); err != nil {
			return nil, fmt.Errorf("sandbox: 建工具 cgroup 父目录: %w", err)
		}
		if err := os.WriteFile(filepath.Join(r.CgroupParent, "cgroup.subtree_control"), []byte("+memory +pids"), 0); err != nil {
			return nil, fmt.Errorf("sandbox: 给工具 cgroup 开 memory、pids 控制器: %w", err)
		}
		dir := filepath.Join(r.CgroupParent, fmt.Sprintf("%s-%d-%d", agent, os.Getpid(), r.seq.Add(1)))
		if err := os.Mkdir(dir, 0o755); err != nil {
			return nil, fmt.Errorf("sandbox: 建工具 cgroup: %w", err)
		}
		g = &toolCgroup{dir: dir}
	default:
		return nil, nil
	}
	mem, pids := r.MemMax, r.PidsMax
	if mem <= 0 {
		mem = defaultMemMax
	}
	if pids <= 0 {
		pids = defaultPidsMax
	}
	for file, val := range map[string]string{
		"memory.max": strconv.FormatInt(mem, 10), "memory.swap.max": "0",
		"pids.max": strconv.Itoa(pids), "memory.oom.group": "1",
	} {
		err := os.WriteFile(filepath.Join(g.dir, file), []byte(val), 0)
		noSwapFile := file == "memory.swap.max" && errors.Is(err, os.ErrNotExist) // 内核没开 swap 记账
		if err != nil && !noSwapFile {
			g.remove()
			return nil, fmt.Errorf("sandbox: 写工具 cgroup 的 %s: %w", file, err)
		}
	}
	f, err := os.OpenFile(g.dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		g.remove()
		return nil, fmt.Errorf("sandbox: 打开工具 cgroup: %w", err)
	}
	g.f = f
	return g, nil
}

func (g *toolCgroup) fd() int { return int(g.f.Fd()) }

func (g *toolCgroup) kill() {
	_ = os.WriteFile(filepath.Join(g.dir, "cgroup.kill"), []byte("1"), 0)
}

func (g *toolCgroup) oomKills() int64 {
	b, err := os.ReadFile(filepath.Join(g.dir, "memory.events"))
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return 0
}

// remove 等组里的进程都退出再删目录，最多等 2 秒。
func (g *toolCgroup) remove() {
	if g.f != nil {
		_ = g.f.Close()
	}
	g.kill()
	if g.borrowed {
		return
	}
	for range 200 {
		if os.Remove(g.dir) == nil || errors.Is(os.Remove(g.dir), os.ErrNotExist) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var _ Runner = (*BashRunner)(nil)
