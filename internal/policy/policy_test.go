package policy

import (
	"path/filepath"
	"slices"
	"testing"
)

var _ Checker = AllowAll{}

// 仓库里的每份能力表都要能解析，防止有人改坏了格式。
func TestLoadRepoPolicies(t *testing.T) {
	files, err := filepath.Glob("../../policies/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("policies/ 下没有能力表")
	}
	for _, f := range files {
		c, err := Load(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if c.Role == "coder" && !slices.Contains(c.Tools.Allow, "ctx_read") {
			t.Errorf("coder 的能力表应当允许 ctx_read")
		}
	}
}
