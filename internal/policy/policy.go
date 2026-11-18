// Package policy 是策略引擎（规划书第 8 章）：解析各角色的能力表，在 Runtime 层
// 检查工具调用，并把能力表翻译成沙箱配置；所有拦截和放行都写审计日志。
//
// 负责人：王浩。
package policy

import (
	"fmt"
	"os"
	"slices"

	"gopkg.in/yaml.v3"
)

// Capability 是一个角色的能力表，对应 policies/<role>.yaml（代码 8.1）。
type Capability struct {
	Role    string `yaml:"role"`
	Sandbox struct {
		Default int            `yaml:"default"` // 默认沙箱级别
		ByTool  map[string]int `yaml:"by_tool"` // 按工具覆盖
	} `yaml:"sandbox"`
	Resources struct {
		MemMax    string `yaml:"mem_max"` // 例如 4GiB
		PidsMax   int    `yaml:"pids_max"`
		TokensMax int64  `yaml:"tokens_max"`
	} `yaml:"resources"`
	Tools struct {
		Allow          []string `yaml:"allow"`
		Deny           []string `yaml:"deny"`
		SnapshotBefore []string `yaml:"snapshot_before"` // 执行前先打快照的高风险工具
	} `yaml:"tools"`
	FS struct {
		RO    []string `yaml:"ro"`
		RW    []string `yaml:"rw"`
		Never []string `yaml:"never"`
	} `yaml:"fs"`
	Network struct {
		Egress []string `yaml:"egress"`
	} `yaml:"network"`
	Taint struct {
		ApproveIfTainted []string `yaml:"approve_if_tainted"`
	} `yaml:"taint"`
	Audit string `yaml:"audit"` // full、deny_only……
}

// Load 读一份能力表。
func Load(path string) (*Capability, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("policy: 读能力表: %w", err)
	}
	var c Capability
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("policy: 解析 %s: %w", path, err)
	}
	if c.Role == "" {
		return nil, fmt.Errorf("policy: %s 缺少 role", path)
	}
	return &c, nil
}

// Decision 是一次检查的结论。
type Decision struct {
	Allow  bool   `json:"allow"`
	Reason string `json:"reason"` // 拒绝时给 Agent 的理由，让它换个做法
	Ask    bool   `json:"ask"`    // 需要人工审批（污点规则，P2）
}

// Checker 在工具调用陷入 tianshud 时做第一层检查（8.3 节）。
type Checker interface {
	CheckTool(agent, role, tool string, args map[string]any) Decision
}

// CheckTool 按角色能力表检查工具名，显式拒绝优先。
func (c *Capability) CheckTool(_ string, role, tool string, _ map[string]any) Decision {
	if c == nil || role == "" || c.Role != role {
		return Decision{Reason: "角色没有匹配的能力表"}
	}
	if slices.Contains(c.Tools.Deny, tool) {
		return Decision{Reason: "能力表明确禁止此工具"}
	}
	if tool == "" || !slices.Contains(c.Tools.Allow, tool) {
		return Decision{Reason: "工具未列入允许清单"}
	}
	return Decision{Allow: true}
}

// AllowAll 全部放行，仅用于开发和测试。
type AllowAll struct{}

func (AllowAll) CheckTool(string, string, string, map[string]any) Decision {
	return Decision{Allow: true, Reason: "开发阶段全部放行"}
}
