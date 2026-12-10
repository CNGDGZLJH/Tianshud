// Package sandbox 是分级沙箱的管理器（规划书第 5 章）：L1 进程级（bwrap、Landlock、
// seccomp）、L3 Firecracker microVM，以及快照池和故障检测。
//
// 负责人：王浩。
// 骨架：接口加一个不隔离的 L0 实现（LocalRunner），让其他人在沙箱做好之前
// 也能跑通工具调用。负责人可以整体改写。
package sandbox

import (
	"context"
	"time"
)

// Level 是隔离级别，和 acb.Sandbox.Level 一致。
type Level int

const (
	L0 Level = 0 // 不隔离，只用于开发和测试
	L1 Level = 1 // 进程级
	L2 Level = 2 // 容器
	L3 Level = 3 // microVM
)

// Spec 描述一次在沙箱里执行的命令（一次工具调用）。
type Spec struct {
	Agent   string        `json:"-"` // 由执行入口填写，不从工具参数读取
	Level   Level         `json:"level"`
	Cmd     []string      `json:"cmd"`     // 命令和参数
	Dir     string        `json:"dir"`     // 工作目录
	Env     []string      `json:"env"`     // 额外的环境变量，KEY=VALUE
	Cgroup  string        `json:"cgroup"`  // 放进哪个 cgroup（相对 cgroup.Root），空表示不放
	Policy  string        `json:"policy"`  // 能力表名字，翻译成 Landlock/seccomp/网络规则
	Timeout time.Duration `json:"timeout"` // 0 表示不限
	Hide    []string      `json:"-"`       // 工作目录里任意深度都要盖住的名字（能力表 fs.never 的“**/名字”）
	// HidePaths 是能力表 fs.never 里的绝对路径。落在工作目录里的，L1 在文件视图里盖住；
	// 工作目录本身在它下面时整个工作目录盖住。工作目录外的宿主文件 L1 本来就看不到。
	HidePaths []string `json:"-"`
}

// Result 是执行结果。
type Result struct {
	SnapshotDir string        `json:"-"` // 宿主保管的执行前快照，后续步骤失败时也要交给调用方。
	ExitCode    int           `json:"exit_code"`
	Stdout      []byte        `json:"stdout"`
	Stderr      []byte        `json:"stderr"`
	Duration    time.Duration `json:"duration"`
	TimedOut    bool          `json:"timed_out"`
	OOMKills    int64         `json:"oom_kills"`   // 工具 cgroup 里发生的 OOM 次数
	RolledBack  bool          `json:"rolled_back"` // 执行后判定为破坏性操作，已回滚到执行前快照
}

// Runner 在沙箱里执行命令。
type Runner interface {
	Run(ctx context.Context, s Spec) (Result, error)
	Level() Level
}

// VMBackend 是 microVM 后端的扩展点（5.3 节）：先实现 Firecracker，有余力再加 StratoVirt。
type VMBackend interface {
	Name() string
	// Boot 冷启动或从快照恢复一台 microVM，返回句柄。
	Boot(ctx context.Context, snapshot string) (handle string, err error)
	// Snapshot 给 microVM 打快照，返回快照路径。
	Snapshot(ctx context.Context, handle string) (path string, err error)
	// Stop 关掉 microVM 并释放资源。
	Stop(ctx context.Context, handle string) error
}
