package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Directory 保存按角色索引的能力表，加载后只读。
type Directory struct {
	roles map[string]*Capability
}

// LoadDir 按能力表声明的角色加载目录中的 YAML 文件。任一文件出错即放弃整批加载。
func LoadDir(dir string) (*Directory, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("policy: 读能力表目录: %w", err)
	}
	roles := make(map[string]*Capability)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		c, err := Load(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if want := strings.TrimSuffix(entry.Name(), ".yaml"); c.Role != want {
			return nil, fmt.Errorf("policy: %s 声明的角色是 %q，文件名应为 %s.yaml", entry.Name(), c.Role, c.Role)
		}
		if roles[c.Role] != nil {
			return nil, fmt.Errorf("policy: %s 重复声明角色 %q", entry.Name(), c.Role)
		}
		roles[c.Role] = c
	}
	return &Directory{roles: roles}, nil
}

func (d *Directory) CheckTool(agent, role, tool string, args map[string]any) Decision {
	return d.roles[role].CheckTool(agent, role, tool, args)
}

// AuditDenyOnly 报告角色的能力表是否写了 audit: deny_only：这样的角色，跑完的工具调用
// （结论 ok、nonzero）只进事件流、不落审计日志；拒绝和出错照样落盘（8.5 节）。
// 没有能力表或角色未知时按 full 处理。
func (d *Directory) AuditDenyOnly(role string) bool {
	if d == nil {
		return false
	}
	c := d.roles[role]
	return c != nil && c.Audit == "deny_only"
}

// Roles 按字母序返回已加载的角色，供启动日志和 tsctl policy check 显示。
func (d *Directory) Roles() []string {
	roles := make([]string, 0, len(d.roles))
	for r := range d.roles {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	return roles
}
