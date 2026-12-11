// Package cgroup 封装 cgroup v2 的建/删/冻结/杀与读数，只依赖标准库。
// 按规划 v0.2 第 3 章步骤 3：每个 Agent 一个子 cgroup，挂在 /sys/fs/cgroup/tianshu 下。
package cgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Manager 管理一棵以 Root 为根的 Agent cgroup 树。
type Manager struct{ Root string }

// Stats 是一次采样结果（对应 ACB.Usage 的 cgroup 侧来源）。
type Stats struct {
	CPUUsec  int64
	MemCur   int64
	MemPeak  int64
	OOMKills int64
	Procs    []int // cgroup.procs 当前进程号
}

// Ensure 创建 Root 目录并在其父级开启所需控制器（+cpu +memory +pids）。
// tianshud 启动时调用一次。
func (m *Manager) Ensure() error {
	// 两层都要启用，缺一不可（cgroup v2 的接口文件只对"父组 subtree_control
	// 里已启用控制器"的孩子存在；否则被 kernfs 置 mode 0，open 报 EACCES——
	// 实测教训，别被 permission denied 误导成文件权限问题）：
	//  ① Dir(Root)（生产即根组）：让 Root 自身拿到 cpu/memory/pids 的 css；
	//  ② Root 本身：让 Root 下的 Agent 组拿到 cpu.weight、memory.high 等文件。
	if err := m.enableOn(filepath.Dir(m.Root)); err != nil {
		return err
	}
	if err := os.MkdirAll(m.Root, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", m.Root, err)
	}
	return m.enableOn(m.Root)
}

// enableOn 在 dir 的 cgroup.subtree_control 上补齐 cpu/memory/pids（幂等）。
// dir 里若已有进程，非根组会返回 EBUSY——Ensure 只在启动早期跑，此时 Root 为空。
func (m *Manager) enableOn(dir string) error {
	want := []string{"cpu", "memory", "pids"}
	avail, err := readControllers(dir, "cgroup.controllers")
	if err != nil {
		return err
	}
	cur, err := readControllers(dir, "cgroup.subtree_control")
	if err != nil {
		return err
	}
	for _, c := range want {
		if !avail[c] {
			return fmt.Errorf("controller %s not available in %s", c, dir)
		}
		if cur[c] {
			continue
		}
		// 实测（D-005）：cpu 启用 EINVAL 的真根因是 CONFIG_RT_GROUP_SCHED=y
		// 拒绝运行时启用 cpu 控制器；需 RT_GROUP_SCHED=n 的内核（-schedx2）。
		if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"),
			[]byte("+"+c), 0o644); err != nil {
			return fmt.Errorf("enable %s on %s: %w（cpu 报 EINVAL 多为 "+
				"CONFIG_RT_GROUP_SCHED=y，见 docs/decisions.md D-005）", c, dir, err)
		}
	}
	return nil
}

func readControllers(dir, file string) (map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, f := range strings.Fields(string(b)) {
		m[strings.TrimPrefix(f, "+")] = true
	}
	return m, nil
}

// Create 建一个 Agent 子 cgroup（name 形如 a-<id>）。
func (m *Manager) Create(name string) error {
	dir := filepath.Join(m.Root, name)
	err := os.Mkdir(dir, 0755)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	// rmdir 仅能删除空 cgroup，保留仍有进程或子组的旧现场。
	if err := os.Remove(dir); err != nil {
		return fmt.Errorf("create fresh cgroup %s: %w", name, err)
	}
	return os.Mkdir(dir, 0755)
}

// Remove 杀掉组内全部进程、等 cgroup.procs 清空后删除目录。
func (m *Manager) Remove(name string) error {
	if err := m.Kill(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		procs, err := m.procs(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil // 已被删
		}
		if err != nil {
			return err
		}
		if len(procs) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("cgroup %s still has procs %v", name, procs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return os.Remove(filepath.Join(m.Root, name))
}

// Procs 返回组内当前进程号（含尚未被收尸的僵尸）。
func (m *Manager) Procs(name string) ([]int, error) { return m.procs(name) }

// procs 读 cgroup.procs。
func (m *Manager) procs(name string) ([]int, error) {
	b, err := os.ReadFile(filepath.Join(m.Root, name, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	var out []int
	for _, line := range strings.Fields(string(b)) {
		if pid, err := strconv.Atoi(line); err == nil {
			out = append(out, pid)
		}
	}
	return out, nil
}

// writeIf 尽力写一个控制文件；文件不存在（内核太老）返回 ErrNotExist 供上层降级。
func (m *Manager) writeIf(name, file, val string) error {
	p := filepath.Join(m.Root, name, file)
	if _, err := os.Stat(filepath.Dir(p)); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(val), 0o644); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return fmt.Errorf("%w (%s)", os.ErrNotExist, file)
		}
		return fmt.Errorf("write %s/%s=%s: %w", name, file, val, err)
	}
	return nil
}

// SetCPUWeight 写 cpu.weight（1..10000）。
func (m *Manager) SetCPUWeight(name string, w int) error {
	return m.writeIf(name, "cpu.weight", strconv.Itoa(w))
}

// SetMemHigh 写 memory.high（0 表示 max）。
func (m *Manager) SetMemHigh(name string, v int64) error {
	return m.writeIf(name, "memory.high", strconv.FormatInt(v, 10))
}

// SetMemMax 写 memory.max。
func (m *Manager) SetMemMax(name string, v int64) error {
	return m.writeIf(name, "memory.max", strconv.FormatInt(v, 10))
}

// SetPidsMax 写 pids.max（防 fork 炸弹）。
func (m *Manager) SetPidsMax(name string, v int) error {
	return m.writeIf(name, "pids.max", strconv.Itoa(v))
}

// Freeze 写 cgroup.freeze 并确认 cgroup.events 的 frozen 达到期望值。
// on=false 时等 frozen 回 0；超时返回错误（挂起没生效必须能被发现）。
func (m *Manager) Freeze(name string, on bool) error {
	v := "0"
	want := "frozen 0"
	if on {
		v = "1"
		want = "frozen 1"
	}
	if err := m.writeIf(name, "cgroup.freeze", v); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(m.Root, name, "cgroup.events"))
		if err != nil {
			return err
		}
		if strings.Contains(string(b), want) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("cgroup %s: want %q, events=%q", name, want, b)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Frozen 读 cgroup.events 的 frozen 字段：1 表示整组已被冻结。
// 退出的 Agent 组可能已被删除，此时返回 os.ErrNotExist，调用方按"未知"处理。
func (m *Manager) Frozen(name string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(m.Root, name, "cgroup.events"))
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, " ")
		if ok && k == "frozen" {
			return strings.TrimSpace(v) == "1", nil
		}
	}
	return false, fmt.Errorf("frozen not in %s/cgroup.events", name)
}

// Kill 向组内全部进程发 SIGKILL。优先用 cgroup.kill（5.14+，原子且覆盖 fork 竞态），
// 老内核退化为逐个 kill。
func (m *Manager) Kill(name string) error {
	if os.Getenv("TIANSHU_M1_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "%s cgroup.kill: %s\n", time.Now().Format("15:04:05.000"), name)
	}
	err := m.writeIf(name, "cgroup.kill", "1")
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	procs, perr := m.procs(name)
	if perr != nil {
		return perr
	}
	for _, pid := range procs {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return nil
}

// AddProc 把一个已存在的进程移入组（Spawn 主路径走 UseCgroupFD，这里兜底/测试用）。
func (m *Manager) AddProc(name string, pid int) error {
	return m.writeIf(name, "cgroup.procs", strconv.Itoa(pid))
}

// FD 打开组目录供 exec.SysProcAttr.CgroupFD 使用；调用方负责 Close
// （或交给 Cmd 启动后由生命周期结束）。返回的 *os.File 必须存活到子进程 exec 完成。
func (m *Manager) FD(name string) (*os.File, error) {
	return os.Open(filepath.Join(m.Root, name))
}

// CgroupID 返回组目录的 inode 号——即内核意义的 cgroup id，
// 第 4 章 ScxEnforcer 写 cg_class map 的键。
func (m *Manager) CgroupID(name string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(filepath.Join(m.Root, name), &st); err != nil {
		return 0, err
	}
	return st.Ino, nil
}

// Stats 采一轮用量。memory.peak 缺失（<5.19）时 MemPeak 回落为 memory.current。
func (m *Manager) Stats(name string) (*Stats, error) {
	d := filepath.Join(m.Root, name)
	s := &Stats{}
	if v, err := readKV(filepath.Join(d, "cpu.stat"), "usage_usec"); err == nil {
		s.CPUUsec = v
	}
	if v, err := readIntFile(filepath.Join(d, "memory.current")); err == nil {
		s.MemCur = v
		s.MemPeak = v
	}
	if v, err := readIntFile(filepath.Join(d, "memory.peak")); err == nil {
		s.MemPeak = v
	}
	if v, err := readKV(filepath.Join(d, "memory.events"), "oom_kill"); err == nil {
		s.OOMKills = v
	}
	procs, err := m.procs(name)
	if err != nil {
		return nil, err
	}
	s.Procs = procs
	return s, nil
}

func readKV(path, key string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, " ")
		if ok && k == key {
			return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
	}
	return 0, fmt.Errorf("key %s not in %s", key, path)
}

func readIntFile(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// OOMKills 返回内核累计计数，进程启动前采样用于区分不同代。
func (m *Manager) OOMKills(id string) (int64, error) {
	return readKV(filepath.Join(m.Root, id, "memory.events"), "oom_kill")
}
