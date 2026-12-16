// Package lifecycle 是 tianshud 的进程生命周期核心：
// Spawn / Transit / Suspend / Resume / Kill / Wait / Recover，
// 按规划 v0.2 第 3 章步骤 4。所有状态修改必须走 Transit（表 3.1 迁移 + 表 3.2 动作）。
package lifecycle

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/cgroup"
	"tianshu/internal/store"
)

var (
	ErrNotFound   = errors.New("agent not found")
	ErrBadTransit = errors.New("illegal state transition")
	ErrNoCmdline  = errors.New("agent has no cmdline (adopted by recover)")
	ErrTimeout    = errors.New("timeout")
)

// Manager 持有全部 ACB 的内存态；SQLite 是它的落盘副本。
type Manager struct {
	mu        sync.Mutex
	store     *store.Store
	cg        *cgroup.Manager
	acbs      map[string]*acb.ACB
	cmds      map[string]*exec.Cmd // 运行中的进程（Recover 收养的没有）
	exitDir   string
	adopted   map[string]bool
	oomBase   map[string]int64
	gens      map[string]int    // 代数：Restart 后旧 watch 结果作废
	killed    map[string]string // Kill 与 watch 的会合标记
	recvWaits map[string]*recvWait
	waiters   map[string]map[chan struct{}]bool
	// sock 是 tianshud 的 Unix socket 路径，Spawn/Restart 显式写进 Agent 的
	// TIANSHU_SOCK（3.4 节），不再依赖 daemon 环境变量恰好带了这个值。
	sock string
	// suspending 标记"正在走 Suspend 流程"：Freeze 成功到 Transit(SUSPENDED)
	// 之间有一小段窗口，采样协程看到 frozen=1 不能误判成外部挂死。
	suspending map[string]bool

	// 无进展的挂死检测（12-16 补）：进程活着、没被冻结，但既不调接口也不用 CPU。
	// hangAfter 为 0 时关闭（tianshud 按配置 hang_timeout_s 打开）。
	hangAfter time.Duration
	active    map[string]int      // 正在处理的、这个 Agent 发来的接口请求数
	progress  map[string]progress // 最近一次有进展的时刻和那时的 CPU 用量

	// OnFailed 是 supervisor 钩子（非零退出时异步调用）。
	OnFailed func(id, reason string)
	// OnRestart 在 Restart 起新一代进程之前同步调用（不持锁）。tianshud 用它
	// 让通信总线把这个 Agent 取走但没处理完的消息放回信箱（bus.MemBus.Requeue），
	// 新进程第一次收信先拿到它，不再丢掉在途消息（12-16）。
	OnRestart func(id string)
}

func NewManager(st *store.Store, cg *cgroup.Manager) *Manager {
	return &Manager{
		store: st, cg: cg,
		acbs:       map[string]*acb.ACB{},
		cmds:       map[string]*exec.Cmd{},
		adopted:    map[string]bool{},
		oomBase:    map[string]int64{},
		gens:       map[string]int{},
		killed:     map[string]string{},
		recvWaits:  map[string]*recvWait{},
		waiters:    map[string]map[chan struct{}]bool{},
		suspending: map[string]bool{},
		active:     map[string]int{},
		progress:   map[string]progress{},
	}
}

// progress 是挂死检测的参照点：at 之后 CPU 用量没涨过 stallCPUUsec、
// 也没有接口请求，就算没有进展。
type progress struct {
	at  time.Time
	cpu int64
}

// stallCPUUsec：两次进展之间 CPU 用量涨不到这么多（50 ms）算没在算东西。
// 睡着的 Python 进程几乎不用 CPU；在真干活的 Agent 一秒就能超过。
const stallCPUUsec = 50_000

// SetHangTimeout 打开无进展挂死检测：READY/THINKING/ACTING 的 Agent 没有在途的
// 接口请求、超过 d 没发过请求、CPU 用量也没涨，就按 FAILED(hang) 交监督者重启。
// d<=0 关闭。
func (m *Manager) SetHangTimeout(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hangAfter = max(d, 0)
}

// BeginRequest 记下一个 Agent 发来的接口请求开始（group 是对端进程所在的 cgroup
// 路径），返回请求结束时调用的函数。请求进行中（等模型、等工具、长轮询收信）
// 不算挂死；开始和结束都算一次进展。不属于任何 Agent 的调用方返回空操作。
func (m *Manager) BeginRequest(group string) func() {
	id, ok := strings.CutPrefix(group, m.cg.Root+"/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return func() {}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.acbs[id]; !ok {
		return func() {}
	}
	m.active[id]++
	m.touchLocked(id)
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.active[id] > 0 {
			m.active[id]--
		}
		m.touchLocked(id)
	}
}

// touchLocked 把进展时刻挪到现在，CPU 参照值不变。
func (m *Manager) touchLocked(id string) {
	p := m.progress[id]
	p.at = time.Now()
	m.progress[id] = p
}

// stalledLocked 判断 Agent 是否「活着但没进展」，并顺手推进参照点。
func (m *Manager) stalledLocked(a *acb.ACB, cpu int64) bool {
	if m.hangAfter <= 0 || m.active[a.ID] > 0 || m.suspending[a.ID] {
		return false
	}
	if m.cmds[a.ID] == nil && !m.adopted[a.ID] {
		return false
	}
	if a.State != acb.Ready && a.State != acb.Thinking && a.State != acb.Acting {
		return false
	}
	now := time.Now()
	p, ok := m.progress[a.ID]
	if !ok || p.at.IsZero() || cpu-p.cpu >= stallCPUUsec || cpu < p.cpu {
		m.progress[a.ID] = progress{at: now, cpu: cpu}
		return false
	}
	return now.Sub(p.at) >= m.hangAfter
}

// SetSocket 记录 tianshud 自己监听的 Unix socket。Spawn/Restart 会把它显式
// 写进子进程的 TIANSHU_SOCK，Agent SDK 因此不再依赖 daemon 的环境变量。
func (m *Manager) SetSocket(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sock = path
}

// agentEnv 组装 Agent 进程的环境：继承 daemon 环境，但显式覆盖
// TIANSHU_AGENT_ID 与 TIANSHU_SOCK（3.4 节）。
func (m *Manager) agentEnv(id string) []string {
	kv := []string{"TIANSHU_AGENT_ID=" + id}
	if m.sock != "" {
		kv = append(kv, "TIANSHU_SOCK="+m.sock)
	}
	return replaceEnv(os.Environ(), kv...)
}

// replaceEnv 先剔除 base 里与 kv 同名的变量再追加。getenv 只取第一个匹配，
// 若直接 append 而 daemon 环境里已有 TIANSHU_SOCK，子进程读到的仍是旧值。
func replaceEnv(base []string, kv ...string) []string {
	drop := make(map[string]bool, len(kv))
	for _, e := range kv {
		if k, _, ok := strings.Cut(e, "="); ok {
			drop[k] = true
		}
	}
	out := make([]string, 0, len(base)+len(kv))
	for _, e := range base {
		if k, _, ok := strings.Cut(e, "="); ok && drop[k] {
			continue
		}
		out = append(out, e)
	}
	return append(out, kv...)
}

// SpawnRequest 描述一次 Agent 创建。
type SpawnRequest struct {
	TaskID, Workdir string
	Role            string
	Parent          string
	Policy          string
	Quota           acb.Quota
	SandboxLevel    int
	Cmd             []string // argv，必填（第 1 周 L0/L1：本地进程）
}

// Spawn 创建 Agent 进程并直接落入其专属 cgroup
// （exec.SysProcAttr.UseCgroupFD，Go 1.22+；规划 3.7 步骤 4 指定的方式）。
func (m *Manager) Spawn(req SpawnRequest) (*acb.ACB, error) {
	if len(req.Cmd) == 0 {
		return nil, errors.New("spawn: cmd required")
	}
	// 沙箱级别只到 L1（进程级：独立 cgroup + 资源上限）。L2/L3 要求把
	// Agent 进程本身搬进容器或 microVM，而模型生成的不信输入——命令与
	// 代码——走的是工具调用路径，由能力表把它送进 microVM（第 5 章 5.3.5）。
	// 这里显式拒绝，避免 ACB 里记着 L3、实际却跑在宿主上。
	if req.SandboxLevel < 0 || req.SandboxLevel > 3 {
		return nil, fmt.Errorf("spawn: 沙箱级别 %d 不合法（取 0..3）", req.SandboxLevel)
	}
	if req.SandboxLevel >= 2 {
		return nil, fmt.Errorf("spawn: 沙箱 L%d 需要把 Agent 进程放进 microVM/容器，当前只实现到 L1；"+
			"不信代码请按能力表把工具放进 L3（见 docs/design-ch5-sandbox.md 5.3.5）", req.SandboxLevel)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if req.Parent != "" {
		parent, ok := m.acbs[req.Parent]
		if !ok {
			return nil, fmt.Errorf("spawn: parent %s not found", req.Parent)
		}
		if parent.Quota.MemMax > 0 && (req.Quota.MemMax <= 0 || req.Quota.MemMax > parent.Quota.MemMax) {
			req.Quota.MemMax = parent.Quota.MemMax
		}
		if req.Workdir == "" {
			req.Workdir = parent.Workdir
		}
		if req.TaskID == "" {
			req.TaskID = parent.TaskID
		}
	}
	seq, err := m.store.NextSeq("agent_seq")
	if err != nil {
		return nil, err
	}
	id := fmt.Sprintf("a-%d", seq)

	if err := m.cg.Create(id); err != nil {
		return nil, fmt.Errorf("spawn: cgroup: %w", err)
	}
	w := req.Quota.CPUWeight
	if w == 0 {
		w = 100
		req.Quota.CPUWeight = w
	}
	if err := m.cg.SetCPUWeight(id, w); err != nil {
		_ = m.cg.Remove(id)
		return nil, err
	}
	if req.Quota.MemHigh > 0 {
		_ = m.cg.SetMemHigh(id, req.Quota.MemHigh)
	}
	if req.Quota.MemMax > 0 {
		if err := m.cg.SetMemMax(id, req.Quota.MemMax); err != nil {
			_ = m.cg.Remove(id)
			return nil, err
		}
	}
	if req.Quota.PidsMax > 0 {
		_ = m.cg.SetPidsMax(id, req.Quota.PidsMax)
	}

	f, err := m.cg.FD(id)
	if err != nil {
		_ = m.cg.Remove(id)
		return nil, err
	}
	defer func() { _ = f.Close() }()

	cmd, err := m.agentCommand(id, 0, req.Cmd)
	if err != nil {
		_ = m.cg.Remove(id)
		return nil, err
	}
	cmd.Dir = req.Workdir
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
	// 3.4 节：显式写 TIANSHU_AGENT_ID 与 TIANSHU_SOCK，不依赖 daemon 环境恰好带了 socket
	cmd.Env = m.agentEnv(id)
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		cmd.Stderr = os.Stderr
	}
	base, err := m.cg.OOMKills(id)
	if err != nil {
		_ = m.cg.Remove(id)
		return nil, err
	}

	// 先登记 ACB 再启动进程：子进程一起来就可能通过 TIANSHU_SOCK 请求 daemon，
	// 那时 API 必须能在 m.acbs 里查到它，否则新生儿会收到 404 或读到空记录。
	now := time.Now()
	a := &acb.ACB{
		ID: id, Parent: req.Parent, Role: req.Role,
		State: acb.New, Created: now, Updated: now,
		CgroupPath: m.cg.Root + "/" + id,
		Sandbox:    acb.Sandbox{Level: req.SandboxLevel},
		Quota:      req.Quota, Policy: req.Policy,
		Cmdline: req.Cmd, Workdir: req.Workdir, TaskID: req.TaskID,
	}
	m.oomBase[id] = base
	m.acbs[id] = a
	if err := m.store.PutACB(a); err != nil {
		delete(m.acbs, id)
		delete(m.oomBase, id)
		_ = m.cg.Remove(id)
		return nil, fmt.Errorf("spawn: 登记 ACB %s: %w", id, err)
	}
	if err := cmd.Start(); err != nil {
		// 启动失败也要留下一条可审计的终态，不能让 NEW 记录永远悬着。
		_ = m.transitLocked(a, acb.Exited, "spawn-failed")
		_ = m.cg.Remove(id)
		return nil, fmt.Errorf("spawn: start: %w", err)
	}

	a.PID = cmd.Process.Pid
	m.cmds[id] = cmd
	m.gens[id]++
	if err := m.transitLocked(a, acb.Ready, "spawn"); err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	go m.watch(id, m.gens[id], cmd)
	return clone(a), nil
}

// watch 等子进程退出并推进状态机（表 3.2 的 exit 行）。
func (m *Manager) watch(id string, gen int, cmd *exec.Cmd) {
	err := cmd.Wait()
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if err != nil && os.Getenv("TIANSHU_M1_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "%s agent exit: id=%s generation=%d pid=%d code=%d wait=%v\n", time.Now().Format("15:04:05.000"), id, gen, cmd.Process.Pid, code, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gens[id] != gen {
		return // 已被 Restart 取代
	}
	a, ok := m.acbs[id]
	if !ok {
		return
	}
	delete(m.cmds, id)

	if reason := m.killed[id]; reason != "" {
		delete(m.killed, id)
		a.ExitCode = code
		_ = m.transitLocked(a, acb.Exited, reason)
		return
	}
	a.ExitCode = code
	if code == 0 {
		if stats, err := m.cg.Stats(id); err == nil {
			a.Usage.MemPeak = max(a.Usage.MemPeak, stats.MemPeak)
		}
		_ = m.transitLocked(a, acb.Exited, "done")
		return
	}
	// 非零退出 = crash（表 3.2：→FAILED，交给 supervisor；0/1 语义歧义已按
	// "0 正常 / 非 0 异常"实现，11.20 冻结前群里确认）
	reason := "crash"
	total, e := m.cg.OOMKills(id)
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "agent %s: oom_kill 计数 %d（基线 %d），events=%v\n", id, total, m.oomBase[id], e)
	}
	if e == nil && total > m.oomBase[id] {
		reason = "oom"
	}
	_ = m.transitLocked(a, acb.Failed, reason)
	if m.OnFailed != nil {
		fn := m.OnFailed
		go fn(id, reason)
	}
}

// Transit 是唯一合法的状态修改入口：CanTransit → 追加 transitions → 落盘 → 唤醒 Wait。
func (m *Manager) Transit(id string, to acb.State, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acbs[id]
	if !ok {
		return ErrNotFound
	}
	return m.transitLocked(a, to, reason)
}

func (m *Manager) transitLocked(a *acb.ACB, to acb.State, reason string) error {
	from := a.State
	if from == to {
		return nil
	}
	// 唯一例外：Kill 语义下任何非终态都能到 EXITED(killed)。
	// 表 3.1 里 ACTING 没有 →EXITED 边（PDF 原文如此，待全组表决），
	// 但 tsctl kill 不能因此卡死。
	force := to == acb.Exited && (reason == "killed" || reason == "timeout")
	orphan := reason == "orphan" && to == acb.Failed && from != acb.Exited
	adoptedExit := m.adopted[a.ID] && to == acb.Exited
	if !force && !orphan && !adoptedExit && !acb.CanTransit(from, to) {
		return fmt.Errorf("%w: %s -> %s (%s)", ErrBadTransit, a.ID, from, to)
	}
	if err := m.store.AppendTransition(a.ID, from, to, reason); err != nil {
		return err
	}
	if from == acb.Waiting {
		delete(m.recvWaits, a.ID)
	}
	a.State = to
	a.Updated = time.Now()
	if reason != "" && (to == acb.Exited || to == acb.Failed) {
		a.ExitReason = reason
	}
	if err := m.store.PutACB(a); err != nil {
		return err
	}
	m.notifyLocked(a.ID)
	return nil
}

// Suspend：先 freeze 成功再改状态（表 3.2：READY→SUSPENDED 置 cgroup.freeze=1）。
func (m *Manager) Suspend(id string) error {
	m.mu.Lock()
	a, ok := m.acbs[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if a.State == acb.Suspended {
		m.mu.Unlock()
		return nil
	}
	// 冻结到迁移之间让采样协程别把这次 freeze 当成外部挂死。
	m.suspending[id] = true
	m.mu.Unlock()

	if err := m.cg.Freeze(id, true); err != nil {
		m.mu.Lock()
		delete(m.suspending, id)
		m.mu.Unlock()
		return fmt.Errorf("suspend: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.suspending, id)
	if err := m.transitLocked(m.acbs[id], acb.Suspended, "suspend"); err != nil {
		_ = m.cg.Freeze(id, false) // 状态机不允许（比如刚变成 EXITED），回滚 freeze
		return err
	}
	return nil
}

// Resume：解冻 + SUSPENDED→READY。
func (m *Manager) Resume(id string) error {
	m.mu.Lock()
	a, ok := m.acbs[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if a.State == acb.New || a.State == acb.Ready || a.State == acb.Thinking || a.State == acb.Acting {
		m.mu.Unlock()
		return nil // 本来就没挂起
	}
	m.mu.Unlock()

	if err := m.cg.Freeze(id, false); err != nil {
		return fmt.Errorf("resume: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.progress, id) // 挂起期间不算无进展
	return m.transitLocked(m.acbs[id], acb.Ready, "resume")
}

// Kill 杀掉 Agent 及其全部子进程（cgroup.kill），异步收敛到 EXITED(killed)；
// 调用方需要确认时用 Wait(id, Exited, ...)。
func (m *Manager) Kill(id, reason string) error {
	m.mu.Lock()
	a, ok := m.acbs[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if a.State == acb.Exited {
		m.mu.Unlock()
		return nil
	}
	if reason != "timeout" {
		reason = "killed"
	}
	defer m.mu.Unlock()
	if err := m.cg.Kill(id); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill %s: %w", id, err)
	}
	if m.cmds[id] == nil {
		return m.transitLocked(a, acb.Exited, reason)
	}
	m.killed[id] = reason
	return nil
}

// Restart 在同一个 ACB 下重跑原命令（supervisor 的 victims 循环用）。
// 调用前 ACB 应处于 FAILED（正常重启，走表内 FAILED→READY）或
// EXITED（被 Kill 后重启，走 restart-reset）；其他状态由迁移表兜底。
func (m *Manager) Restart(id string) error {
	m.mu.Lock()
	a, ok := m.acbs[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if len(a.Cmdline) == 0 {
		m.mu.Unlock()
		return ErrNoCmdline
	}
	m.gens[id]++ // 作废旧 watch
	m.mu.Unlock()
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "%s restart 开始: id=%s state=%s restarts=%d\n", time.Now().Format("15:04:05.000"), id, a.State, a.Restarts)
	}

	if err := m.cg.Freeze(id, false); err != nil {
		return fmt.Errorf("restart: thaw: %w", err)
	}
	// 重启不沿用旧 cgroup：内核 6.18.48 的 kill_seq 比对有偏差——
	// cgroup_css_set_fork()（kernel/cgroup/cgroup.c:6738）在 kargs->cgrp 尚未
	// 赋值时读的是**父组**的 kill_seq，cgroup_post_fork()（:6937/:6976）却拿
	// **目标组**的值去比；只要目标组被 cgroup.kill 过（kill_seq>0），二者永久
	// 不等，之后 fork 进去的子进程出生即 SIGKILL（实测 code=-1，6 ms 内死亡，
	// oom_kill 计数为 0）。所以先清空旧组再删掉重建，让新组的 kill_seq 归零。
	if err := m.cg.Remove(id); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("restart: 清空旧 cgroup: %w", err)
	}
	if err := m.cg.Create(id); err != nil {
		return fmt.Errorf("restart: 重建 cgroup: %w", err)
	}
	// 新目录的 cpu.weight 等回到默认值，按 ACB 里的额度重填一次。
	if w := a.Quota.CPUWeight; w > 0 {
		if err := m.cg.SetCPUWeight(id, w); err != nil {
			return fmt.Errorf("restart: 恢复 cpu.weight: %w", err)
		}
	}
	if a.Quota.MemHigh > 0 {
		_ = m.cg.SetMemHigh(id, a.Quota.MemHigh)
	}
	if a.Quota.MemMax > 0 {
		if err := m.cg.SetMemMax(id, a.Quota.MemMax); err != nil {
			return fmt.Errorf("restart: 恢复 memory.max: %w", err)
		}
	}
	if a.Quota.PidsMax > 0 {
		_ = m.cg.SetPidsMax(id, a.Quota.PidsMax)
	}

	f, err := m.cg.FD(id)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	cmd, err := m.agentCommand(id, a.Restarts+1, a.Cmdline)
	if err != nil {
		return err
	}
	cmd.Dir = a.Workdir
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
	// 3.4 节：显式写 TIANSHU_AGENT_ID 与 TIANSHU_SOCK（重启路径与 Spawn 保持一致）
	cmd.Env = m.agentEnv(id)
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		cmd.Stderr = os.Stderr
	}
	base, err := m.cg.OOMKills(id)
	if err != nil {
		return err
	}
	if m.OnRestart != nil {
		m.OnRestart(id)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("restart: start: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.oomBase[id] = base
	delete(m.progress, id) // 新一代重新计时（新 cgroup 的 CPU 用量也从 0 开始）
	a.PID = cmd.Process.Pid
	a.Restarts++
	m.cmds[id] = cmd
	m.gens[id]++
	gen := m.gens[id]
	// 仅 EXITED 需要显式重置（兄弟被 Kill 后的重启路径）：表 3.1 不允许
	// EXITED→READY，重置为 NEW 开新一代并记 transition 供审计。
	// FAILED 走表内合法边 FAILED→READY（3.2 本就有此边），不绕过表。
	if a.State == acb.Exited {
		from := a.State
		a.State = acb.New
		a.ExitCode, a.ExitReason = 0, ""
		if err := m.store.AppendTransition(a.ID, from, acb.New, "restart-reset"); err != nil {
			_ = cmd.Process.Kill()
			return err
		}
	}
	if err := m.transitLocked(a, acb.Ready, "restart"); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	go m.watch(id, gen, cmd)
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "%s restart 启动: id=%s generation=%d pid=%d\n", time.Now().Format("15:04:05.000"), id, gen, cmd.Process.Pid)
	}
	return nil
}

// Wait 阻塞到状态变化（target 非空则要等到 target）或超时。
// 对应 GET /v1/agents/{id}/wait（表 2.1 长轮询）。
func (m *Manager) Wait(id string, target *acb.State, timeout time.Duration) (*acb.ACB, error) {
	deadline := time.After(timeout)
	// 不用 defer：本函数在持锁/放锁之间反复切换，defer 与 deadline 分支的
	// 手动 Unlock 叠加会 double unlock（itest 实测 fatal: unlock of unlocked）。
	m.mu.Lock()
	for {
		a, ok := m.acbs[id]
		if !ok {
			m.mu.Unlock()
			return nil, ErrNotFound
		}
		done := target != nil && a.State == *target
		if target == nil {
			done = a.State == acb.Exited || a.State == acb.Failed
		}
		if done {
			c := clone(a)
			m.mu.Unlock()
			return c, nil
		}
		ch := make(chan struct{})
		if m.waiters[id] == nil {
			m.waiters[id] = map[chan struct{}]bool{}
		}
		m.waiters[id][ch] = true
		m.mu.Unlock()
		select {
		case <-ch:
			m.mu.Lock() // 重新持锁进入下一轮检查
		case <-deadline:
			m.mu.Lock()
			delete(m.waiters[id], ch)
			c := clone(m.acbs[id])
			m.mu.Unlock()
			return c, ErrTimeout
		}
	}
}

// Get / List 返回快照副本，供 API 层。
func (m *Manager) Get(id string) (*acb.ACB, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acbs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return clone(a), nil
}

func (m *Manager) List() []*acb.ACB {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*acb.ACB
	for _, a := range m.acbs {
		out = append(out, clone(a))
	}
	return out
}

// UpdateUsage 从 cgroup 采样写回 ACB；发现 oom_kill 增量则按表 3.2 置 FAILED(oom)，
// 发现"被冻结但不是我们挂起的"则置 FAILED(hang) 交给监督者。
// tianshud 的 1 秒 ticker 调用（第 8 章 obs 的雏形）。
func (m *Manager) UpdateUsage(id string) {
	st, err := m.cg.Stats(id)
	if err != nil {
		return
	}
	// 组已被删除（Agent 已回收）时这里是 ErrNotExist，按"没冻结"处理。
	frozen, ferr := m.cg.Frozen(id)

	m.mu.Lock()
	a, ok := m.acbs[id]
	if !ok || a.State == acb.Exited {
		m.mu.Unlock()
		return
	}
	// 接管的进程不是当前 daemon 的子进程。组清空后内核无法再提供 wait 状态。
	if m.adopted[id] && len(st.Procs) == 0 && m.cmds[id] == nil {
		a.Usage.MemPeak = max(a.Usage.MemPeak, st.MemPeak)
		code, reason := m.recordedExit(a)
		a.ExitCode = code
		if st.OOMKills > m.oomBase[id] {
			reason = "oom"
		}
		if a.State == acb.Failed {
			reason = a.ExitReason
		}
		if err := m.transitLocked(a, acb.Exited, reason); err == nil {
			delete(m.adopted, id)
		}
		m.mu.Unlock()
		return
	}
	a.Usage.CPUUsec = st.CPUUsec
	a.Usage.MemPeak = st.MemPeak
	_ = m.store.PutACB(a)
	// 冻结但没有走 Suspend 流程：外部（chaos hang、人工 freeze）把 Agent 挂死了。
	// SUSPENDED / FAILED 已有归属，NEW 还没有进程可挂，都不算。
	hang := ferr == nil && frozen && !m.suspending[id] &&
		a.State != acb.Suspended && a.State != acb.Failed &&
		acb.CanTransit(a.State, acb.Failed)
	// 没冻结、进程也活着，但长时间既不调接口也不用 CPU（死等、死锁、睡死）。
	stalled := !hang && ferr == nil && !frozen && len(st.Procs) > 0 &&
		m.stalledLocked(a, st.CPUUsec) && acb.CanTransit(a.State, acb.Failed)
	m.mu.Unlock()

	if os.Getenv("TIANSHU_M1_TRACE") == "1" && (frozen || ferr != nil) {
		fmt.Fprintf(os.Stderr, "%s 采样: id=%s state=%s frozen=%v ferr=%v suspending=%v hang=%v\n", time.Now().Format("15:04:05.000"), id, a.State, frozen, ferr, m.suspending[id], hang)
	}
	if !hang && !stalled {
		return
	}
	if err := m.Transit(id, acb.Failed, "hang"); err != nil {
		slog.Warn("lifecycle: 标记挂死失败", "agent", id, "err", err)
		return
	}
	if stalled {
		slog.Warn("lifecycle: Agent 长时间无进展（hang），转 FAILED 交监督者", "agent", id, "after", m.hangAfter)
	} else {
		slog.Warn("lifecycle: 检测到 Agent 被冻结（hang），转 FAILED 交监督者", "agent", id)
	}
	if m.OnFailed != nil {
		fn := m.OnFailed
		go fn(id, "hang")
	}
}

// RestoreStep 在启动下一代进程前持久化监督树选定的检查点步号。
func (m *Manager) RestoreStep(id string, step int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acbs[id]
	if !ok {
		return ErrNotFound
	}
	next := *a
	next.Step = step
	if err := m.store.PutACB(&next); err != nil {
		return err
	}
	a.Step = step
	return nil
}

// AddLLMUsage 把一次模型调用的用量累加进 ACB.Usage 并落盘（模型网关记账，4.6 节）。
func (m *Manager) AddLLMUsage(id string, prompt, cached, output int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acbs[id]
	if !ok {
		return ErrNotFound
	}
	a.Usage.PromptTokens += prompt
	a.Usage.CachedTokens += cached
	a.Usage.OutputTokens += output
	a.Usage.LLMCalls++
	if err := m.store.PutACB(a); err != nil {
		return fmt.Errorf("lifecycle: 记模型用量 %s: %w", id, err)
	}
	return nil
}

// AddToolCall 给 Agent 的工具调用次数加一（Usage.ToolCalls）。工具调用接口每收到一个合法的请求记一次，
// 被能力表拒绝的也算（和观测面板的口径一致）。12.10 之前这个字段没有人写，面板上一直是 0。
func (m *Manager) AddToolCall(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acbs[id]
	if !ok {
		return ErrNotFound
	}
	a.Usage.ToolCalls++
	if err := m.store.PutACB(a); err != nil {
		return fmt.Errorf("lifecycle: 记工具调用 %s: %w", id, err)
	}
	return nil
}

// RefreshAll 对全部非终态 Agent 调 UpdateUsage。
func (m *Manager) RefreshAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.acbs))
	for id, a := range m.acbs {
		if a.State != acb.Exited {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.UpdateUsage(id)
	}
}

// Recover 实现 3.6 崩溃恢复：读 SQLite 全部非 EXITED 的 ACB，
// 组里还有进程 → 收养（无 cmd，Kill 走 cgroup）；没有进程 → FAILED(orphan)。
func (m *Manager) Recover() error {
	all, err := m.store.ListACB()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range all {
		m.acbs[a.ID] = a
		m.gens[a.ID]++
		if a.State == acb.Exited {
			continue
		}
		procs, err := m.cg.Stats(a.ID)
		if err == nil && len(procs.Procs) > 0 {
			m.adopted[a.ID] = true
			m.oomBase[a.ID] = procs.OOMKills
			a.PID = procs.Procs[0] // 收养：状态保持库里的值
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取恢复组 %s: %w", a.ID, err)
		}
		if code, reason := m.recordedExit(a); reason != "unknown" {
			m.adopted[a.ID] = true
			a.ExitCode = code
			if err := m.transitLocked(a, acb.Exited, reason); err != nil {
				return err
			}
			delete(m.adopted, a.ID)
			continue
		}
		if err := m.transitLocked(a, acb.Failed, "orphan"); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) notifyLocked(id string) {
	for ch := range m.waiters[id] {
		close(ch)
	}
	delete(m.waiters, id)
}

func clone(a *acb.ACB) *acb.ACB {
	b := *a
	return &b
}
