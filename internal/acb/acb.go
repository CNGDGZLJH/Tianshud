// Package acb 定义 Agent 控制块（ACB）和 Agent 的状态机（规划书第 3 章，代码 3.1）。
//
// 负责人：刘金河。字段名就是接口里 JSON 的字段名，三个人都按它来。
// 状态：待冻结（11 月 20 日冻结，之后只加不改）。
//
// 规矩：任何模块都不能直接改 ACB.State，必须经过 lifecycle.Transit。
package acb

import "time"

// State 是 Agent 的状态，转换规则见 transitions。
type State string

const (
	New       State = "NEW"       // 已创建，等待准入
	Ready     State = "READY"     // 资源已就绪，等调度器选中
	Thinking  State = "THINKING"  // 正在等模型回复
	Acting    State = "ACTING"    // 正在执行工具调用
	Waiting   State = "WAITING"   // 等消息、等子 Agent、等人工审批
	Suspended State = "SUSPENDED" // 已冻结或已快照，不占 CPU
	Failed    State = "FAILED"    // 崩溃、超时、OOM，等监督者处理
	Exited    State = "EXITED"    // 已退出，等父 Agent 回收（类似僵尸进程）
)

// ACB 是 Agent 控制块，相当于进程的 PCB。所有字段都持久化到 SQLite。
type ACB struct {
	ID       string    `json:"id"`       // a-<递增号>
	Parent   string    `json:"parent"`   // 父 Agent，根 Agent 为空
	Role     string    `json:"role"`     // planner、coder、tester……
	TaskID   string    `json:"task_id"`  // 正在执行的任务
	State    State     `json:"state"`    // 只能经 lifecycle.Transit 修改
	Priority int       `json:"priority"` // 调度器算出的动态优先级
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`

	// 和操作系统资源的对应关系（表 3.1）
	CgroupPath string  `json:"cgroup"`  // /sys/fs/cgroup/tianshu/a-<id>
	PID        int     `json:"pid"`     // Agent 主进程（在沙箱里时是沙箱进程）
	Sandbox    Sandbox `json:"sandbox"` // 沙箱信息（第 5 章）
	Quota      Quota   `json:"quota"`   // 资源配额（第 4 章）

	// 上下文与权限
	CtxView string `json:"ctx_view"` // 上下文视图 ID（第 6 章）
	Policy  string `json:"policy"`   // 能力表名字（第 8 章）
	Mailbox string `json:"mailbox"`  // 信箱 ID（第 7 章）

	// Cmdline 是 Spawn 用的 argv（第 1 周新增字段，只增不改符合冻结规则，
	// supervisor 重启与 3.6 崩溃恢复都依赖它；11.20 冻结时报备）。
	Workdir string   `json:"workdir,omitempty"`
	Cmdline []string `json:"cmdline,omitempty"`

	// 统计与容错
	Usage      Usage  `json:"usage"`
	Step       int    `json:"step"`        // 已完成的步数，检查点按步编号
	Restarts   int    `json:"restarts"`    // 已被监督者重启的次数
	ExitCode   int    `json:"exit_code"`   // 退出码
	ExitReason string `json:"exit_reason"` // done、killed、oom、timeout、crash
}

// Sandbox 记录 Agent 所在的沙箱。
type Sandbox struct {
	Level    int    `json:"level"`    // 0 不隔离，1 进程级，2 容器，3 microVM
	Handle   string `json:"handle"`   // 沙箱管理器内部的句柄
	Snapshot string `json:"snapshot"` // 最近一次快照的路径
}

// Quota 是 Agent 的资源配额，会被写进它的 cgroup。
type Quota struct {
	CPUWeight int   `json:"cpu_weight"` // 写入 cpu.weight，1..10000
	MemHigh   int64 `json:"mem_high"`   // 写入 memory.high（字节）
	MemMax    int64 `json:"mem_max"`    // 写入 memory.max（字节）
	PidsMax   int   `json:"pids_max"`   // 写入 pids.max
	TokensMax int64 `json:"tokens_max"` // 整个生命周期的 token 预算
}

// Usage 是 Agent 的累计用量。
type Usage struct {
	PromptTokens int64 `json:"prompt_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	LLMCalls     int   `json:"llm_calls"`
	ToolCalls    int   `json:"tool_calls"`
	CPUUsec      int64 `json:"cpu_usec"` // 从 cpu.stat 读
	MemPeak      int64 `json:"mem_peak"` // 从 memory.peak 读
}

// transitions 列出全部合法转换，其余一律拒绝并记日志。
var transitions = map[State][]State{
	New: {Ready, Exited},
	// READY→FAILED：规划书图 3.1 缺边——进程还没进 THINKING 就崩溃是
	// 第 1 周最常见的失败形态（sleep/false/工具启动失败），实测 itest
	// 因此卡死（watch 标 FAILED 被拒）。11.20 冻结时报备。
	Ready:     {Thinking, Waiting, Suspended, Failed, Exited},
	Thinking:  {Acting, Waiting, Ready, Failed, Exited},
	Acting:    {Thinking, Failed},
	Waiting:   {Ready, Suspended, Failed, Exited},
	Suspended: {Ready, Exited},
	Failed:    {Ready, Exited},
}

// CanTransit 判断 from 到 to 是否合法。
func CanTransit(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}
