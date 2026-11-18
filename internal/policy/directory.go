package policy

import (
	"fmt"
	"os"
	"path/filepath"
)

type rolePolicies map[string]*Capability

// LoadDir 按能力表声明的角色加载目录中的 YAML 文件。任一文件出错即放弃整批加载。
func LoadDir(dir string) (Checker, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("policy: 读能力表目录: %w", err)
	}
	roles := make(rolePolicies)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		c, err := Load(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if roles[c.Role] != nil {
			return nil, fmt.Errorf("policy: %s 重复声明角色 %q", entry.Name(), c.Role)
		}
		roles[c.Role] = c
	}
	return roles, nil
}

func (roles rolePolicies) CheckTool(agent, role, tool string, args map[string]any) Decision {
	return roles[role].CheckTool(agent, role, tool, args)
}
