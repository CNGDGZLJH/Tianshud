// Package config 读 tianshud 的配置文件（configs/*.yaml）。
//
// 负责人：刘金河（守护进程）；gateway 一节由安南维护。
package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// DefaultSocket 是正式部署时的 socket 路径（需要 root 建 /run/tianshu）。
const DefaultSocket = "/run/tianshu/tianshud.sock"

// Config 是 tianshud 的全部配置。
type Config struct {
	M1WorkRoot  string `yaml:"m1_workroot"`
	Socket      string `yaml:"socket"`       // Unix socket 路径；环境变量 TIANSHU_SOCK 优先
	DataDir     string `yaml:"data_dir"`     // SQLite、blobs/ 等数据放在这里
	PoliciesDir string `yaml:"policies_dir"` // 能力表目录
	Enforcer    string `yaml:"enforcer"`     // noop、cgroup、sched_ext
	// HangTimeoutS：Agent 活着但这么多秒既不调接口也不用 CPU，就按挂死交监督者重启；0 关闭（12-16 补）
	HangTimeoutS int               `yaml:"hang_timeout_s"`
	Gateway      GatewayConfig     `yaml:"gateway"`
	Context      ContextConfig     `yaml:"context"`
	Experiment   *ExperimentConfig `yaml:"experiment"`
	Capacity     CapacityConfig    `yaml:"capacity"`
	// TaintApproval 打开后，Agent 视图里有不可信段（工具输出、外部内容）时，能力表 taint.approve_if_tainted
	// 里的工具一律拒绝，等人工审批（8.4 节）。审批入口还没做，这一版是「有污点就拒绝」，默认关。
	TaintApproval bool     `yaml:"taint_approval"`
	L3            L3Config `yaml:"l3"`
}

// CapacityConfig 配置任务准入预算，省略的维度沿用默认值。
type CapacityConfig struct {
	Mem *float64 `yaml:"mem"` // 字节
	CPU *float64 `yaml:"cpu"` // 等效核数
	LLM *float64 `yaml:"llm"` // 每秒调用数
	KV  *float64 `yaml:"kv"`  // token 数
	VM  *float64 `yaml:"vm"`  // microVM 数
}

// ExperimentConfig 隔离场景三的 cgroup 并配置调度消融。
type ExperimentConfig struct {
	Cgroup    string `yaml:"cgroup"`
	Order     string `yaml:"order"`
	Admission bool   `yaml:"admission"`
	MemoryMiB int64  `yaml:"memory_mib"`
}

// L3Config 是 microVM 沙箱和快照池（第 5 章，王浩维护）。firecracker 为空表示不开 L3。
type L3Config struct {
	Firecracker   string `yaml:"firecracker"`    // firecracker 二进制的绝对路径
	Kernel        string `yaml:"kernel"`         // guest 内核 vmlinux 的绝对路径
	RootFS        string `yaml:"rootfs"`         // make rootfs 做的只读根盘的绝对路径
	Dir           string `yaml:"dir"`            // 金快照和各 VM 的目录，默认 data_dir/l3；启动时清空其中的 pool 子目录
	PoolSize      int    `yaml:"pool_size"`      // 池里常备几台已恢复的 VM
	MemMiB        int    `yaml:"mem_mib"`        // 每台 VM 的内存，默认 256
	KeepSnapshots int    `yaml:"keep_snapshots"` // 每台 VM 保留的执行前快照个数，默认 3
}

// ContextConfig 是上下文管理器的配置（第 6 章，安南维护）。做 E2 消融实验时逐项打开。
type ContextConfig struct {
	Budget         int    `yaml:"budget"`          // 每个 Agent 视图默认的 token 预算，超了按算法 6.1 压缩；0 表示不限
	Layout         string `yaml:"layout"`          // stable（默认，稳定前缀布局）或 naive（框架默认顺序，对照用）
	SwapOut        *bool  `yaml:"swap_out"`        // 超过 2000 token 的工具结果换出成存根，默认开
	Compress       string `yaml:"compress"`        // 超预算时怎么压：swap-drop（默认，换出和丢弃）、full（再加摘要）、off
	SummaryBackend string `yaml:"summary_backend"` // 摘要用的后端，空表示用网关的默认后端
}

// GatewayConfig 是模型网关的配置。
type GatewayConfig struct {
	Default   string    `yaml:"default"`    // 默认后端名字
	MaxTokens int64     `yaml:"max_tokens"` // 全局 token 上限，防止费用超支；0 表示不限
	Backends  []Backend `yaml:"backends"`
}

// Backend 是一个模型后端。API 密钥不写在配置里，写环境变量名，运行时去读。
type Backend struct {
	Name         string `yaml:"name"`
	BaseURL      string `yaml:"base_url"`
	Model        string `yaml:"model"`
	APIKeyEnv    string `yaml:"api_key_env"`    // 例如 DEEPSEEK_API_KEY
	MaxInflight  int    `yaml:"max_inflight"`   // 最大并发
	TokensPerMin int64  `yaml:"tokens_per_min"` // 每分钟 token 数
	// 缓存亲和与 KV 准入（6.6 节、4.6 节第 3 条），由模型网关使用
	AffinityWindow   int     `yaml:"affinity_window"`    // 亲和的优先级窗口，1 只在同优先级里亲和，0 关闭
	Group            string  `yaml:"group"`              // 同组的后端是同一模型的几个实例，按前缀指纹选实例
	KVCapacityTokens int64   `yaml:"kv_capacity_tokens"` // KV cache 容量（token），0 不做 KV 准入
	KVRatio          float64 `yaml:"kv_ratio"`           // KV 占用上限，默认 0.9
	// 出错处理（规划书 5.4 节）：429、5xx、超时按指数退避重试，用尽后熔断这个后端，熔断期间转给 fallback
	Retries  int    `yaml:"retries"`   // 重试次数，0 取默认 3，-1 不重试
	BreakerS int    `yaml:"breaker_s"` // 熔断秒数，0 取默认 30
	Fallback string `yaml:"fallback"`  // 备用后端的名字，空表示不切换
	// ExtraBody 原样并进发给这个后端的请求体，放后端专用的参数。vLLM 上的 Qwen3 靠它关思考模式
	// （chat_template_kwargs: {enable_thinking: false}，#9）。B0 读同一项，两边请求体一样。
	// 不能覆盖 model、messages、tools 这些标准字段，写了网关启动时报错。
	ExtraBody map[string]any `yaml:"extra_body"`
}

// Load 读配置文件并填默认值。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: 读 %s: %w", path, err)
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("config: 解析 %s: %w", path, err)
	}
	if s := os.Getenv("TIANSHU_SOCK"); s != "" {
		c.Socket = s
	}
	if c.Socket == "" {
		c.Socket = DefaultSocket
	}
	if c.Enforcer == "" {
		c.Enforcer = "noop"
	}
	return &c, nil
}
