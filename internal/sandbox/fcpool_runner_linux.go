package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"tianshu/guest/protocol"
)

// PoolRunner 把快照池接到工具执行上（L3）：Agent 第一次调 L3 工具时从池里分到一台独占的 VM，
// 并把它的工作目录拷进 VM 的 /work/repo；之后这个 Agent 的 L3 工具调用都在这台 VM 里执行。
// Agent 退出（Alive 返回 false）后由 Reap 回收。执行前快照每台 VM 只留最近 Keep 个。
// 带执行前快照的调用执行后，若 /work/repo 下一半以上的文件没了、或者 guest 不再应答，
// 自动把 VM 换回执行前快照，并在输出末尾告诉 Agent（和 L1 的 BashRunner 同一条规则）。
type PoolRunner struct {
	Pool    *VMPool
	Workdir func(agent string) (string, error) // 服务端记录的 Agent 工作目录；返回空串表示不拷
	Alive   func(agent string) bool            // Agent 还活着吗，Reap 用
	Keep    int                                // 每台 VM 保留的执行前快照个数，默认 3
	// OnAcquire 在给 Agent 分到 VM 后调用（日志、统计用），took 含拷工作目录的时间。
	OnAcquire func(agent string, vm *VM, took time.Duration)

	mu    sync.Mutex
	vms   map[string]*VM
	locks sync.Map // Agent → *sync.Mutex，同一个 Agent 的 L3 调用排队执行（回滚要换掉整台 VM）
}

// 拷进 VM 的工作目录上限：单个文件同 put 的上限，总量 64 MiB；跳过 .git 和其他隐藏项。
const maxRepoBytes = 64 << 20

func (*PoolRunner) Level() Level { return L3 }

func (r *PoolRunner) Run(ctx context.Context, s Spec) (Result, error) { return r.run(ctx, s, false) }

func (r *PoolRunner) RunWithSnapshot(ctx context.Context, s Spec) (Result, error) {
	return r.run(ctx, s, true)
}

func (r *PoolRunner) run(ctx context.Context, s Spec, snapshot bool) (Result, error) {
	m, _ := r.locks.LoadOrStore(s.Agent, &sync.Mutex{})
	lock := m.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	vm, err := r.vm(ctx, s)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandbox: L3 执行（%s）: %v\n", s.Agent, err)
		return Result{}, err
	}
	g := GuestExecRunner{Sockets: map[string]string{s.Agent: vm.VSock}, Snapshots: map[string]*GuestSnapshots{vm.VSock: vm.Snap}}
	if !snapshot {
		res, err := g.Run(ctx, s)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sandbox: L3 执行（%s）: %v\n", s.Agent, err)
		}
		return res, err
	}
	before, _ := countRepo(ctx, vm)
	res, err := g.RunWithSnapshot(ctx, s)
	if res.SnapshotDir != "" {
		after, alive := countRepo(ctx, vm)
		lost := max(before-after, 0)
		if !alive || before >= 4 && lost*2 > before {
			if rbErr := r.Pool.Rollback(ctx, vm, res.SnapshotDir); rbErr != nil {
				err = errors.Join(err, rbErr)
			} else if alive {
				res.Stdout = append(res.Stdout, fmt.Sprintf("\n[天枢] 这条命令删掉了 /work/repo 下 %d 个文件中的 %d 个，判定为破坏性操作，已把 microVM 回滚到执行前快照。\n", before, lost)...)
			} else {
				res.Stdout = append(res.Stdout, "\n[天枢] 这条命令执行后 microVM 不再应答，已回滚到执行前快照。\n"...)
			}
		}
	}
	r.prune(vm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandbox: L3 执行（%s）: %v\n", s.Agent, err)
	}
	return res, err
}

// 根盘里不一定有 find，用 bash 自己数（不跟符号链接）。
const countScript = `shopt -s globstar nullglob dotglob; n=0; for f in /work/repo/**; do [ -f "$f" ] && [ ! -L "$f" ] && n=$((n+1)); done; echo $n`

// countRepo 数 VM 里 /work/repo 下的普通文件；第二个返回值为 false 表示 guest 没有应答。
func countRepo(ctx context.Context, vm *VM) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := GuestExec(ctx, vm.VSock, protocol.ExecRequest{
		Cmd: []string{"/bin/bash", "-c", countScript}, Dir: "/", TimeoutMS: 10000,
	})
	if err != nil {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscan(string(out.Stdout), &n); err != nil {
		return 0, true
	}
	return n, true
}

// VM 返回已经分给这个 Agent 的 VM（还没分时为 nil），给回滚和观测用。
func (r *PoolRunner) VM(agent string) *VM {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.vms[agent]
}

// vm 返回 Agent 独占的 VM，第一次调用时分配并拷工作目录；s 的 Hide、HidePaths（能力表 fs.never）
// 指的文件不拷进去，和 L1 在文件视图里盖住的是同一批。
func (r *PoolRunner) vm(ctx context.Context, s Spec) (*VM, error) {
	agent := s.Agent
	if agent == "" || r.Pool == nil {
		return nil, errors.New("sandbox: L3 执行需要 Agent 和快照池")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if vm := r.vms[agent]; vm != nil {
		return vm, nil
	}
	start := time.Now()
	vm, err := r.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("sandbox: 给 %s 分配 microVM: %w", agent, err)
	}
	// 没有工作目录可拷时也建好 /work/repo（通用 bash 在那里执行）
	if out, err := GuestExec(ctx, vm.VSock, protocol.ExecRequest{Cmd: []string{"mkdir", "-p", "/work/repo"}, Dir: "/", TimeoutMS: 10000}); err != nil || out.Exit != 0 {
		_ = r.Pool.Release(vm)
		return nil, fmt.Errorf("sandbox: 在 microVM 里建 /work/repo: %v %s", err, out.Stderr)
	}
	if r.Workdir != nil {
		dir, err := r.Workdir(agent)
		if err == nil && dir != "" {
			err = copyRepo(dir, hiddenEntries(dir, s.Hide, s.HidePaths), func(p string, data []byte, mode uint32) error {
				return GuestPut(ctx, vm.VSock, p, data, mode)
			})
		}
		if err != nil {
			_ = r.Pool.Release(vm)
			return nil, fmt.Errorf("sandbox: 把 %s 的工作目录拷进 microVM: %w", agent, err)
		}
	}
	if r.vms == nil {
		r.vms = make(map[string]*VM)
	}
	r.vms[agent] = vm
	if r.OnAcquire != nil {
		r.OnAcquire(agent, vm, time.Since(start))
	}
	return vm, nil
}

// copyRepo 把宿主工作目录里的普通文件经 put 拷到 VM 的 /work/repo 下（不跟符号链接，跳过隐藏项）。
// hide 是 hiddenEntries 算出的相对路径（"." 表示整个工作目录）：fs.never 里不以点开头的名字、
// 落在工作目录里的绝对路径，以前也会被拷进 VM，L3 里能读到，eBPF 又看不进 guest（12.16 补审）。
func copyRepo(dir string, hide []string, put func(path string, data []byte, mode uint32) error) error {
	if slices.Contains(hide, ".") {
		return nil
	}
	total := 0
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if p != dir && (strings.HasPrefix(d.Name(), ".") || slices.Contains(hide, rel)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += int(info.Size())
		if total > maxRepoBytes {
			return fmt.Errorf("工作目录超过 %d MiB", maxRepoBytes>>20)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return put(path.Join("/work/repo", filepath.ToSlash(rel)), data, uint32(info.Mode().Perm()))
	})
}

// prune 只留最近 Keep 个执行前快照（每个都是完整内存文件，几百 MB）。
func (r *PoolRunner) prune(vm *VM) {
	keep := r.Keep
	if keep <= 0 {
		keep = 3
	}
	entries, err := os.ReadDir(vm.Snap.Directory)
	if err != nil || len(entries) <= keep {
		return
	}
	type snap struct {
		name string
		mod  time.Time
	}
	var snaps []snap
	for _, e := range entries {
		if info, err := e.Info(); err == nil && e.IsDir() && strings.HasPrefix(e.Name(), "snapshot-") {
			snaps = append(snaps, snap{e.Name(), info.ModTime()})
		}
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].mod.Before(snaps[j].mod) })
	for _, s := range snaps[:max(len(snaps)-keep, 0)] {
		if err := os.RemoveAll(filepath.Join(vm.Snap.Directory, s.name)); err != nil {
			fmt.Fprintf(os.Stderr, "sandbox: 回收快照 %s: %v\n", s.name, err)
		}
	}
}

// Release 收回分给某个 Agent 的 VM。
func (r *PoolRunner) Release(agent string) error {
	r.mu.Lock()
	vm := r.vms[agent]
	delete(r.vms, agent)
	r.mu.Unlock()
	if vm == nil {
		return nil
	}
	return r.Pool.Release(vm)
}

// Reap 回收所有已经不在运行的 Agent 的 VM，返回回收了哪些。
func (r *PoolRunner) Reap() []string {
	if r.Alive == nil {
		return nil
	}
	r.mu.Lock()
	var dead []string
	for a := range r.vms {
		if !r.Alive(a) {
			dead = append(dead, a)
		}
	}
	r.mu.Unlock()
	slices.Sort(dead)
	for _, a := range dead {
		if err := r.Release(a); err != nil {
			fmt.Fprintf(os.Stderr, "sandbox: 回收 %s 的 microVM: %v\n", a, err)
		}
	}
	return dead
}

// Close 收回全部 VM 并关掉快照池。
func (r *PoolRunner) Close() error {
	r.mu.Lock()
	agents := make([]string, 0, len(r.vms))
	for a := range r.vms {
		agents = append(agents, a)
	}
	r.mu.Unlock()
	var errs []error
	for _, a := range agents {
		errs = append(errs, r.Release(a))
	}
	return errors.Join(append(errs, r.Pool.Close())...)
}

var _ Runner = (*PoolRunner)(nil)
