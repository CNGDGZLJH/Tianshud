// Package lifecycle 负责 Agent 的创建、挂起、恢复、终止和监督树（规划书第 3 章）。
//
// 负责人：刘金河。
// 骨架：这里只给出接口，负责人可以整体改写。
//
// 规矩：ACB 的状态只能经过 Transit 修改。Transit 先检查 acb.CanTransit，
// 再写 SQLite 日志，再改内存里的 ACB，最后发事件。
package lifecycle

import (
	"context"

	"tianshu/internal/acb"
)

// Signal 是发给 Agent 的控制信号，对应 POST /v1/agents/{id}/signal。
type Signal string

const (
	SigSuspend Signal = "suspend"
	SigResume  Signal = "resume"
	SigKill    Signal = "kill"
)

// SpawnSpec 描述要创建的 Agent，对应 POST /v1/agents 的请求体。
type SpawnSpec struct {
	Role    string    `json:"role"`    // planner、coder、tester……
	Program []string  `json:"program"` // Agent 程序和参数，例如 ["python3", "coder.py"]
	Parent  string    `json:"parent"`  // 父 Agent，根 Agent 为空
	TaskID  string    `json:"task_id"` // 要执行的任务
	Policy  string    `json:"policy"`  // 能力表名字，默认与 Role 相同
	Quota   acb.Quota `json:"quota"`   // 资源配额，零值表示用能力表里的默认值
}

// RestartPolicy 是监督者处理子 Agent 故障的策略（表 3.3）。
type RestartPolicy string

const (
	OneForOne  RestartPolicy = "one_for_one"  // 只重启出故障的那个
	RestForOne RestartPolicy = "rest_for_one" // 重启它和在它之后启动、依赖它的
	Escalate   RestartPolicy = "escalate"     // 不重启，报告上一级
)

// Manager 管理全部 Agent 的生命周期。
type Manager interface {
	// Spawn 创建 Agent：分配 ACB、建 cgroup、套沙箱、启动程序。
	Spawn(ctx context.Context, spec SpawnSpec) (*acb.ACB, error)
	// Get 读一个 Agent 的 ACB 快照。
	Get(id string) (*acb.ACB, error)
	// List 列出全部 Agent。
	List() []*acb.ACB
	// Transit 是修改状态的唯一入口。
	Transit(id string, to acb.State, reason string) error
	// Signal 挂起、恢复或杀死 Agent。
	Signal(id string, sig Signal) error
	// Wait 阻塞到 Agent 退出，返回它最后的 ACB。
	Wait(ctx context.Context, id string) (*acb.ACB, error)
}
