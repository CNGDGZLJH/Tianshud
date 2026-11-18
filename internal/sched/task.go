package sched

import "time"

// TaskState 是任务的状态。
type TaskState string

const (
	TaskPending TaskState = "PENDING" // 依赖还没完成
	TaskReady   TaskState = "READY"   // 依赖都完成了，在就绪队列里
	TaskRunning TaskState = "RUNNING"
	TaskDone    TaskState = "DONE"
	TaskFailed  TaskState = "FAILED"
)

// Resources 是资源需求估计，准入控制用它判断放不放得下（4.5 节）。
// 待冻结：具体维度由负责人定。
type Resources struct {
	CPU    float64 `json:"cpu"`    // 核数
	Mem    int64   `json:"mem"`    // 字节
	Tokens int64   `json:"tokens"` // 预计的 token 数
}

// Task 是交给某个角色的 Agent 去完成的一件事（定义 4.1）。
// Agent 执行中可以经 POST /v1/tasks 派生新任务，成为 DAG 里的新节点。
type Task struct {
	ID       string    `json:"id"`
	Parent   string    `json:"parent"`   // 派生它的任务，根任务为空
	Role     string    `json:"role"`     // 由哪种角色的 Agent 执行
	Deps     []string  `json:"deps"`     // 依赖的任务，全部完成后才就绪
	Prompt   string    `json:"prompt"`   // 任务说明
	CtxRefs  []string  `json:"ctx_refs"` // 输入的上下文段（第 6 章）
	Demand   Resources `json:"demand"`   // 资源需求估计
	Rank     float64   `json:"rank"`     // 关键路径长度（越大越紧急）
	State    TaskState `json:"state"`
	Enqueued time.Time `json:"enqueued"` // 进入就绪队列的时间，用于老化
}
