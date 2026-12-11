// Package supervisor 实现规划 3.5 的监督树与算法 3.11（OnFailure）。
// 挂在 lifecycle.Manager 的 OnFailed 钩子上：Agent 非零退出/OOM 时按策略重启。
package supervisor

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/lifecycle"
	"tianshu/internal/store"
)

// Strategy 是监督策略（表 3.3）。
type Strategy string

const (
	OneForOne  Strategy = "one_for_one"  // 只重启失败的那个（默认）
	RestForOne Strategy = "rest_for_one" // 重启失败者及其后创建的兄弟
	Escalate   Strategy = "escalate"     // 不重启，向上冒泡
)

// Supervisor 按父 Agent 分组管理重启。
type Supervisor struct {
	mu     sync.Mutex
	lc     *lifecycle.Manager
	st     *store.Store
	strat  map[string]Strategy // 父 Agent id（"" = 根层）→ 策略
	maxRes int
	window time.Duration
	// failures 记录窗口内的失败时刻（重启次数 = 窗口内计数；
	// ACB.Restarts 单独记录累计次数）。
	failures map[string][]time.Time
	// 等待：escalate 到根之后 Agent 标 EXITED(crash)。
	quiet bool // 测试用：跳过 backoff 睡眠
}

// New 创建监督器并接管 lc 的 OnFailed 钩子。
// maxRestarts / window 对应 3.5 "window 内重启超过 max_restarts 则 escalate"。
// 规划原文 OCR 有损（"window 5"），默认 3 次 / 60 秒，冻结前群里确认。
func New(lc *lifecycle.Manager, st *store.Store, maxRestarts int, window time.Duration) *Supervisor {
	if maxRestarts <= 0 {
		maxRestarts = 3
	}
	if window <= 0 {
		window = time.Minute
	}
	s := &Supervisor{
		lc: lc, st: st, strat: map[string]Strategy{},
		maxRes: maxRestarts, window: window,
		failures: map[string][]time.Time{},
	}
	lc.OnFailed = s.OnFailure
	return s
}

// SetQuiet 关闭 backoff 睡眠（单元测试用）。
func (s *Supervisor) SetQuiet(q bool) { s.quiet = q }

// SetStrategy 给某个父节点的子群指定策略。
func (s *Supervisor) SetStrategy(parent string, st Strategy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.strat[parent] = st
}

// OnFailure 是算法 3.11 的实现。异步调用，内部自锁。
func (s *Supervisor) OnFailure(id, reason string) {
	a, err := s.lc.Get(id)
	if err != nil {
		return
	}
	s.mu.Lock()
	now := time.Now()
	kept := s.failures[id][:0]
	for _, t := range s.failures[id] {
		if now.Sub(t) <= s.window {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	s.failures[id] = kept
	inWindow := len(kept)
	strat := s.strat[a.Parent]
	if strat == "" {
		strat = OneForOne
	}
	s.mu.Unlock()

	// 按窗口内的失败频率判断。
	// 失败次数 = 重启次数 + 1：第 maxRes+1 次失败（即 maxRes 次重启都没救活）
	// 才 escalate，与 M1 验收 4 "重启 3 次后 EXITED(crash)" 对齐。
	if strat == Escalate || inWindow > s.maxRes {
		s.escalate(a, strat, reason)
		return
	}

	victims := []string{a.ID}
	if strat == RestForOne {
		victims = append(victims, s.laterSiblings(a)...)
	}
	for _, vid := range victims {
		// 失败者本身：状态已是 FAILED 且进程已死，绝不能 Kill——Kill 的
		// 同步分支会硬编码 EXITED(killed)，覆盖 crash 语义、让 escalate 的
		// reason 写不进去（from==to noop），还会把 restart 审计链搅乱。
		// Restart 内部已 thaw+cg.Kill 清残留，直接走表内 FAILED→READY。
		// 兄弟（rest_for_one）：还活着，必须 Kill→EXITED(killed)→reset 重启。
		if vid != a.ID {
			_ = s.lc.Kill(vid, "restart") // kill_cgroup(v)
		}
		if err := s.restoreCheckpoint(vid); err != nil {
			slog.Error("恢复检查点步号失败", "agent", vid, "err", err)
			_ = s.lc.Transit(vid, acb.Exited, "crash")
			continue
		}
		s.sleepBackoff(vid)
		if err := s.lc.Restart(vid); err != nil {
			// 起不来：标 EXITED(crash)，不再循环（防死循环）
			slog.Warn("supervisor: 重启失败", "agent", vid, "err", err)
			_ = s.lc.Transit(vid, acb.Exited, "crash")
		}
	}
}

// escalate：本 Agent 放弃重启 → EXITED(crash)；若其父有 rest_for_one/one_for_one
// 监督则等价于父视角的一次子失败——第 1 周先落到"标记 + 冒泡一层"，
// 完整冒泡树在第 2 周与 bus/events 一起接。
func (s *Supervisor) escalate(a *acb.ACB, strat Strategy, reason string) {
	if strat == Escalate || a.Parent == "" || strat == OneForOne || strat == RestForOne {
		// 达到上限：无论策略，失败者本身 EXITED(crash)（表 3.2 FAILED→EXITED）
		_ = s.lc.Transit(a.ID, acb.Exited, reason)
	}
	if a.Parent != "" && strat == Escalate {
		s.lc.OnFailed(a.Parent, fmt.Sprintf("child %s: %s", a.ID, reason))
	}
}

// laterSiblings：同父、创建时间晚于 a 的兄弟（rest_for_one 的 victims）。
func (s *Supervisor) laterSiblings(a *acb.ACB) []string {
	var out []string
	for _, b := range s.lc.List() {
		if b.State != acb.Exited && b.Parent == a.Parent && b.Created.After(a.Created) && b.ID != a.ID {
			out = append(out, b.ID)
		}
	}
	sort.Strings(out)
	return out
}

// restoreCheckpoint：第 1 周实现 = 把 ACB.Step 回退到最后检查点步号。
// blob 的上下文恢复是第 5/6 章（王浩/安南）接管的扩展点。
func (s *Supervisor) restoreCheckpoint(id string) error {
	ck, err := s.st.LastCheckpoint(id)
	if errors.Is(err, sql.ErrNoRows) {
		return s.lc.RestoreStep(id, 0)
	}
	if err != nil {
		return err
	}
	return s.lc.RestoreStep(id, ck.Step)
}

func (s *Supervisor) sleepBackoff(id string) {
	if s.quiet {
		return
	}
	a, err := s.lc.Get(id)
	n := 0
	if err == nil && a.Restarts < 4 {
		n = a.Restarts
	}
	d := time.Duration(1<<n) * time.Second // 1s, 2s, 4s（3.5）
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	time.Sleep(d)
}
