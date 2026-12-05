// Package policy 是策略引擎（规划书第 8 章）：解析各角色的能力表，在 Runtime 层
// 检查工具调用，并把能力表翻译成沙箱配置；所有拦截和放行都写审计日志。
//
// 负责人：王浩。
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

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

// Load 读一份能力表并做完整校验（validate）。字段名写错、级别越界、
// 工具清单自相矛盾都直接报错，让 tianshud 在启动时就停下，而不是运行到一半才拒绝。
func Load(path string) (*Capability, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("policy: 读能力表: %w", err)
	}
	var c Capability
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true) // 未知字段（多半是拼错）一律报错
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("policy: %s 是空文件", path)
		}
		var te *yaml.TypeError
		if errors.As(err, &te) {
			// yaml.v3 的原文会把整个 Go 结构体类型打出来，换成一句人话
			msgs := make([]string, len(te.Errors))
			for i, m := range te.Errors {
				msgs[i] = unknownField.ReplaceAllString(m, "未知字段 $1（多半是拼错了）")
			}
			return nil, fmt.Errorf("policy: 解析 %s: %s", path, strings.Join(msgs, "；"))
		}
		return nil, fmt.Errorf("policy: 解析 %s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("policy: %s: %w", path, err)
	}
	return &c, nil
}

var (
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	memPattern   = regexp.MustCompile(`^[0-9]+([KMGT]i?B?)?$`)
	unknownField = regexp.MustCompile(`field (\S+) not found in type .*`)
	hostPattern  = regexp.MustCompile(`^[A-Za-z0-9.*-]+(:[0-9]+)?$`)
)

// validate 检查能力表内部是否一致。只查表本身，不查工具是否已在守护进程注册：
// 未注册的工具在调用时返回 503，表里可以先写上将来要用的工具。
func (c *Capability) validate() error {
	if c.Role == "" {
		return errors.New("缺少 role")
	}
	if !namePattern.MatchString(c.Role) {
		return fmt.Errorf("role %q 只能用小写字母、数字和下划线", c.Role)
	}
	if c.Sandbox.Default < 1 || c.Sandbox.Default > 3 {
		return fmt.Errorf("sandbox.default 必须是 1 到 3，现在是 %d（L0 不隔离，不能作为工具的执行级别）", c.Sandbox.Default)
	}
	lists := []struct {
		field string
		tools []string
	}{
		{"tools.allow", c.Tools.Allow}, {"tools.deny", c.Tools.Deny},
		{"tools.snapshot_before", c.Tools.SnapshotBefore}, {"taint.approve_if_tainted", c.Taint.ApproveIfTainted},
	}
	for _, l := range lists {
		seen := map[string]bool{}
		for _, t := range l.tools {
			if !namePattern.MatchString(t) {
				return fmt.Errorf("%s 里的工具名 %q 只能用小写字母、数字和下划线", l.field, t)
			}
			if seen[t] {
				return fmt.Errorf("%s 里的工具 %q 重复", l.field, t)
			}
			seen[t] = true
		}
	}
	for _, t := range c.Tools.Deny {
		if slices.Contains(c.Tools.Allow, t) {
			return fmt.Errorf("工具 %q 同时出现在 tools.allow 和 tools.deny", t)
		}
	}
	for tool, level := range c.Sandbox.ByTool {
		if !slices.Contains(c.Tools.Allow, tool) {
			return fmt.Errorf("sandbox.by_tool 给 %q 指定了级别，但它不在 tools.allow 里", tool)
		}
		if level < 1 || level > 3 {
			return fmt.Errorf("sandbox.by_tool 里 %q 的级别必须是 1 到 3，现在是 %d", tool, level)
		}
	}
	for _, t := range c.Tools.SnapshotBefore {
		if !slices.Contains(c.Tools.Allow, t) {
			return fmt.Errorf("tools.snapshot_before 里的 %q 不在 tools.allow 里", t)
		}
		// L3 打 microVM 快照；L1 只有通用 bash 有目录检查点（BashRunner，定义 5.1）。
		if lv := c.level(t); lv != 3 && (t != "bash" || lv != 1) {
			return fmt.Errorf("tools.snapshot_before 里的 %q 要在 L3 执行（L1 只有 bash 支持目录检查点），现在是 L%d", t, lv)
		}
	}
	for _, t := range c.Taint.ApproveIfTainted {
		if !slices.Contains(c.Tools.Allow, t) {
			return fmt.Errorf("taint.approve_if_tainted 里的 %q 不在 tools.allow 里", t)
		}
	}
	if c.Resources.MemMax != "" && !memPattern.MatchString(c.Resources.MemMax) {
		return fmt.Errorf("resources.mem_max %q 应写成字节数或带 K、M、G、T 单位（如 4GiB）", c.Resources.MemMax)
	}
	if c.Resources.PidsMax < 0 || c.Resources.TokensMax < 0 {
		return errors.New("resources.pids_max 和 tokens_max 不能是负数")
	}
	fsLists := []struct {
		field string
		paths []string
	}{{"fs.ro", c.FS.RO}, {"fs.rw", c.FS.RW}, {"fs.never", c.FS.Never}}
	for _, l := range fsLists {
		for _, p := range l.paths {
			if p == "" || strings.ContainsAny(p, "\x00\n") {
				return fmt.Errorf("%s 里有空路径或含控制字符的路径", l.field)
			}
			if l.field != "fs.never" && !strings.HasPrefix(p, "/") {
				return fmt.Errorf("%s 里的 %q 要写绝对路径", l.field, p)
			}
		}
	}
	for _, p := range c.FS.RW {
		if slices.Contains(c.FS.Never, p) {
			return fmt.Errorf("%q 同时出现在 fs.rw 和 fs.never", p)
		}
	}
	for _, h := range c.Network.Egress {
		if !hostPattern.MatchString(h) {
			return fmt.Errorf("network.egress 里的 %q 应写成主机名或 IP（可带端口），不要带协议和路径", h)
		}
	}
	switch c.Audit {
	case "", "full", "deny_only":
	default:
		return fmt.Errorf("audit 只能是 full 或 deny_only，现在是 %q", c.Audit)
	}
	return nil
}

// level 是工具的执行级别：by_tool 覆盖 default。
func (c *Capability) level(tool string) int {
	if l, ok := c.Sandbox.ByTool[tool]; ok {
		return l
	}
	return c.Sandbox.Default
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
