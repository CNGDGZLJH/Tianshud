// Package sched 实现第 4 章两级调度的用户态部分（第 1 周：P0 步骤 1、2）：
// 任务 DAG、HEFT 式 rank（式 4.1）、优先级 p(t)（式 4.2）、准入算法（程序 4.5）。
package sched

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"
)

// Resources 是准入用的五维资源向量 d=(d_mem,d_cpu,d_llm,d_kv,d_vm)（4.5）。
type Resources struct {
	Mem float64 `json:"mem"` // bytes
	CPU float64 `json:"cpu"` // 等效核数
	LLM float64 `json:"llm"` // 每秒 LLM 调用
	KV  float64 `json:"kv"`  // KV cache tokens
	VM  float64 `json:"vm"`  // microVM 数
}

func (r Resources) Add(o Resources) Resources {
	return Resources{r.Mem + o.Mem, r.CPU + o.CPU, r.LLM + o.LLM, r.KV + o.KV, r.VM + o.VM}
}

func (r Resources) Sub(o Resources) Resources {
	return r.Add(Resources{-o.Mem, -o.CPU, -o.LLM, -o.KV, -o.VM})
}

// Fits 判断叠加需求后是否仍在容量内：A + d ≤ C（4.5）。
func (r Resources) Fits(cap Resources) bool {
	return r.Mem <= cap.Mem && r.CPU <= cap.CPU && r.LLM <= cap.LLM && r.KV <= cap.KV && r.VM <= cap.VM
}

// TaskState 是任务状态（定义 4.1）。
type TaskState string

const (
	Pending TaskState = "PENDING"
	Ready   TaskState = "READY"
	Running TaskState = "RUNNING"
	Done    TaskState = "DONE"
	Failed  TaskState = "FAILED"
)

// Task 对应定义 4.1（internal/sched/task.go 的内容并入本文件，第 1 周不再拆）。
type Task struct {
	TimeoutS int       `json:"timeout_s,omitempty"`
	ID       string    `json:"id"`
	Parent   string    `json:"parent,omitempty"` // 派生它的任务
	Role     string    `json:"role"`
	Deps     []string  `json:"deps,omitempty"`
	Prompt   string    `json:"prompt,omitempty"`
	Program  []string  `json:"program,omitempty"`
	Workdir  string    `json:"workdir,omitempty"`
	CtxRefs  []string  `json:"ctx_refs,omitempty"`
	Demand   Resources `json:"demand"`
	// Est 是首次执行前的时长估计（秒）。规划定义 4.1 未含此字段，作为可缺省
	// 新增字段提交（冻结规则允许"只增"），缺省 1.0。
	Est   float64   `json:"est,omitempty"`
	Rank  float64   `json:"rank"`
	State TaskState `json:"state"`
	// AgentID 是 RUNNING 任务对应的 Agent（onStart 回调回填）。
	AgentID  string    `json:"agent_id,omitempty"`
	Enqueued time.Time `json:"enqueued"`
	// MemEstimated 表示 Demand.Mem 是按角色历史峰值估出来的（调用方没声明）。估计只用于准入，
	// 不作为 Agent 的 memory.max：同一角色的任务内存差别可能很大，拿估计当硬上限会把大任务 OOM 杀掉。
	// 可缺省新增字段。
	MemEstimated bool `json:"mem_estimated,omitempty"`
}

// 式 4.2 的常数。
const (
	AlphaEMA = 0.3  // ĉ ← α·c + (1−α)·ĉ
	BetaAge  = 0.05 // p(t) = rank(t) + β·w(t)，等 20 秒 ≈ 1 个 rank 单位
)

// OnStart 在任务被准入后调用（tianshud 里接 lifecycle.Spawn）。
type OnStart func(t *Task)

// Sched 是 DAG 调度器。API 多线程访问，内部加锁。
type Sched struct {
	mu       sync.Mutex
	tasks    map[string]*Task
	succs    map[string][]string
	est      map[string]float64 // ĉ(t)，秒
	capacity Resources
	admitted Resources
	ranks    map[string]float64
	onStart  OnStart
	now      func() time.Time
	// admitGate 由 PSI 反馈注入（4.5）：返回 false 时暂停准入新任务。
	// nil 表示不设门（默认放行），不影响第 1 周行为。
	save           func(*Task) error
	admitGate      func() bool
	fifo           bool
	roleEst        map[string]RoleEstimate
	saveCompletion func(*Task, RoleEstimate) error
}

// UseFIFO 让实验按入队顺序选择已就绪任务，仍保留依赖和容量约束。
func (s *Sched) UseFIFO() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fifo = true
}

// New 创建调度器。cap 是准入容量 C；onStart 可为 nil（纯测试）。
func New(cap Resources, onStart OnStart) *Sched {
	return &Sched{
		tasks: map[string]*Task{}, succs: map[string][]string{},
		est: map[string]float64{}, ranks: map[string]float64{},
		capacity: cap, onStart: onStart, now: time.Now,
	}
}

// SetNow 注入时钟（测试用）。
func (s *Sched) SetNow(f func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = f
}

// SetAdmitGate 注入准入门（4.5 PSI 反馈）：f 返回 false 时 Admit 暂停放行新任务。
// 传 nil 取消门。由 tianshud 把 PressureGate 的判定接进来。
func (s *Sched) SetAdmitGate(f func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admitGate = f
}

var ErrDepMissing = errors.New("dep not found")

// Submit 登记任务：deps 里的 ID 必须已存在（表 2.1 POST /v1/tasks 的校验）。
// 依赖全 DONE → READY，否则 PENDING。
func (s *Sched) Submit(t *Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.ID == "" {
		return errors.New("sched: task id required")
	}
	if _, dup := s.tasks[t.ID]; dup {
		return fmt.Errorf("sched: task %s already exists", t.ID)
	}
	for _, d := range t.Deps {
		if _, ok := s.tasks[d]; !ok {
			return fmt.Errorf("%w: %s", ErrDepMissing, d)
		}
		s.succs[d] = append(s.succs[d], t.ID)
	}
	if t.Parent != "" {
		if _, ok := s.tasks[t.Parent]; !ok {
			return fmt.Errorf("%w: parent %s", ErrDepMissing, t.Parent)
		}
	}
	if t.Enqueued.IsZero() {
		t.Enqueued = s.now()
	}
	if t.Est <= 0 {
		t.Est = 1.0
	}
	if peak := s.roleEst[t.Role].MemoryBytes; t.Demand.Mem == 0 && peak > 0 {
		// 仅在未声明内存需求时使用历史估计，保留余量应对峰值变化。
		t.Demand.Mem = math.Ceil(2 * peak)
		t.MemEstimated = true
	}
	t.State = Pending
	if s.allDepsDoneLocked(t) {
		t.State = Ready
	}
	if err := s.persist(t); err != nil {
		return err
	}
	s.tasks[t.ID] = t
	s.est[t.ID] = t.Est
	s.applyRoleDuration(t)
	s.recomputeRanksLocked()
	return nil
}

// Complete 提交完成状态与角色样本，随后释放资源并唤醒后继。
func (s *Sched) Complete(id string, actual time.Duration, memPeak int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("sched: task %s not found", id)
	}
	if t.State == Done {
		return nil
	}
	next := *t
	next.State = Done
	est := s.roleEst[t.Role]
	est.Seconds = smooth(est.Seconds, actual.Seconds())
	est.MemoryBytes = smooth(est.MemoryBytes, float64(memPeak))
	var err error
	if s.saveCompletion != nil {
		err = s.saveCompletion(&next, est)
	} else {
		err = s.persist(&next)
	}
	if err != nil {
		return fmt.Errorf("sched: 保存任务 %s 完成状态: %w", id, err)
	}
	if t.State == Running {
		s.admitted = s.admitted.Sub(t.Demand)
	}
	*t = next
	if s.roleEst != nil {
		s.roleEst[t.Role] = est
		for _, task := range s.tasks {
			if task.Role == t.Role {
				s.applyRoleDuration(task)
			}
		}
	} else {
		s.est[id] = smooth(s.est[id], actual.Seconds())
	}
	s.unlockSuccessorsLocked(id)
	s.recomputeRanksLocked()
	return nil
}

// Fail 标记任务失败并释放额度；后继保持 PENDING（第 2 周接 supervisor 冒泡）。
func (s *Sched) Fail(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("sched: task %s not found", id)
	}
	if t.State == Running {
		s.admitted = s.admitted.Sub(t.Demand)
	}
	t.State = Failed
	if err := s.persist(t); err != nil {
		return err
	}
	s.recomputeRanksLocked()
	return nil
}

func (s *Sched) allDepsDoneLocked(t *Task) bool {
	for _, d := range t.Deps {
		if dt, ok := s.tasks[d]; !ok || dt.State != Done {
			return false
		}
	}
	return true
}

func (s *Sched) unlockSuccessorsLocked(doneID string) {
	for _, sid := range s.succs[doneID] {
		st := s.tasks[sid]
		if st.State == Pending && s.allDepsDoneLocked(st) {
			st.State = Ready
		}
	}
}

// recomputeRanksLocked 按式 4.1 rank(t)=ĉ(t)+max_{s∈succ(t)} rank(s) 全图重算。
// 拓扑序（Kahn）后逆序代入；DAG 已在 Submit 保证（deps 必须先存在，天然无环）。
func (s *Sched) recomputeRanksLocked() {
	indeg := map[string]int{}
	for id := range s.tasks {
		indeg[id] = len(s.tasks[id].Deps)
	}
	var order []string
	queue := []string{}
	for id, d := range indeg {
		if d == 0 {
			queue = append(queue, id)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		order = append(order, id)
		for _, su := range s.succs[id] {
			indeg[su]--
			if indeg[su] == 0 {
				queue = append(queue, su)
			}
		}
	}
	s.ranks = map[string]float64{}
	for i := len(order) - 1; i >= 0; i-- {
		id := order[i]
		r := s.est[id]
		var mx float64
		for _, su := range s.succs[id] {
			if s.ranks[su] > mx {
				mx = s.ranks[su]
			}
		}
		s.ranks[id] = r + mx
	}
	for id, t := range s.tasks {
		t.Rank = s.ranks[id]
	}
}

// Priority 是式 4.2：p(t) = rank(t) + β·w(t)，w 为入队后等待秒数。
func (s *Sched) Priority(id string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.priorityLocked(id)
}

func (s *Sched) priorityLocked(id string) float64 {
	t := s.tasks[id]
	w := s.now().Sub(t.Enqueued).Seconds()
	if w < 0 {
		w = 0
	}
	return s.ranks[id] + BetaAge*w
}

// Admit 执行程序 4.5：READY 按 p(t) 降序 first-fit；第一个放不下的任务记为
// reserved，后续任务必须"自己放得下且给 reserved 也留得下"才准入。
// 返回本轮启动的任务 ID（onStart 在锁外回调）。
func (s *Sched) Admit() []string {
	s.mu.Lock()
	if s.admitGate != nil && !s.admitGate() {
		// PSI 内存压力超阈值：暂停准入新任务（4.5），已在跑的不受影响。
		s.mu.Unlock()
		return nil
	}
	ready := []*Task{}
	for _, t := range s.tasks {
		if t.State == Ready {
			ready = append(ready, t)
		}
	}
	sort.Slice(ready, func(i, j int) bool {
		if !s.fifo {
			pi, pj := s.priorityLocked(ready[i].ID), s.priorityLocked(ready[j].ID)
			if pi != pj {
				return pi > pj
			}
		}
		if !ready[i].Enqueued.Equal(ready[j].Enqueued) {
			return ready[i].Enqueued.Before(ready[j].Enqueued)
		}
		return ready[i].ID < ready[j].ID
	})
	var started []string
	var reserved *Task
	for _, t := range ready {
		next := s.admitted.Add(t.Demand)
		if !next.Fits(s.capacity) {
			if reserved == nil {
				reserved = t // 第一个放不下的记为 reserved
			}
			continue
		}
		if reserved != nil {
			// 程序 4.5：reserved 未放行前，后续任务必须"自己放得下
			// 且给 reserved 也留得下"，否则大任务会被小任务流饿死。
			if !next.Add(reserved.Demand).Fits(s.capacity) {
				continue
			}
		}
		t.State = Running
		if err := s.persist(t); err != nil {
			t.State = Ready
			slog.Error("任务准入落盘失败", "task", t.ID, "err", err)
			continue
		}
		s.admitted = next
		started = append(started, t.ID)
	}
	s.mu.Unlock()

	if s.onStart != nil {
		for _, id := range started {
			s.mu.Lock()
			t := s.tasks[id]
			s.mu.Unlock()
			s.onStart(t)
		}
	}
	return started
}

// Get / List / Admitted 供 API 与观测。
func (s *Sched) Get(id string) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return nil, fmt.Errorf("sched: task %s not found", id)
	}
	c := *t
	return &c, nil
}

func (s *Sched) List() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Task
	for _, t := range s.tasks {
		c := *t
		out = append(out, &c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SetAgent 记录任务对应的 Agent（onStart 实现里回填）。
func (s *Sched) SetAgent(id, agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tasks[id]; ok {
		t.AgentID = agentID
		if err := s.persist(t); err != nil {
			slog.Error("绑定任务 Agent 落盘失败", "err", err)
		}
	}
}

func (s *Sched) Admitted() Resources {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admitted
}

func (s *Sched) persist(t *Task) error {
	if s.save != nil {
		return s.save(t)
	}
	return nil
}

// Restore 在开始监听和准入之前重建任务依赖与占用的资源。
func (s *Sched) Restore(tasks []*Task, save func(*Task) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.save = save
	for _, t := range tasks {
		s.tasks[t.ID] = t
		s.est[t.ID] = t.Est
		for _, dep := range t.Deps {
			s.succs[dep] = append(s.succs[dep], t.ID)
		}
		if t.State == Running {
			s.admitted = s.admitted.Add(t.Demand)
		}
	}
	for _, t := range tasks {
		if t.State == Pending && s.allDepsDoneLocked(t) {
			t.State = Ready
		}
	}
	s.recomputeRanksLocked()
}
