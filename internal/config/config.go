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
	Socket      string        `yaml:"socket"`       // Unix socket 路径；环境变量 TIANSHU_SOCK 优先
	DataDir     string        `yaml:"data_dir"`     // SQLite、blobs/ 等数据放在这里
	PoliciesDir string        `yaml:"policies_dir"` // 能力表目录
	Enforcer    string        `yaml:"enforcer"`     // noop、cgroup、sched_ext
	Gateway     GatewayConfig `yaml:"gateway"`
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
