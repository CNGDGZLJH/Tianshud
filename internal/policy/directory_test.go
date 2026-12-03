package policy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestScenarioRolePolicies(t *testing.T) {
	dir, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	for role, tools := range map[string][]string{
		"planner":  {"list_dir", "grep", "read_file"},
		"reviewer": {"read_file"},
		"tester":   {"read_file", "bash"},
	} {
		c := dir.roles[role]
		if c == nil || !slices.Equal(c.Tools.Allow, tools) || c.Sandbox.Default != 1 ||
			!dir.CanRead(role, "src/demo.py") || dir.CanRead(role, ".git/config") || dir.CanRead(role, "src/.env") {
			t.Fatalf("角色 %s 的场景权限不符合约定", role)
		}
		if role == "tester" && (c.Sandbox.ByTool["bash"] != 3 || !slices.Contains(c.Tools.SnapshotBefore, "bash")) {
			t.Fatal("Tester 的通用命令需要 L3 执行前快照")
		}
	}
}

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("coder.yaml", "role: coder\nsandbox: {default: 1}\ntools: {allow: [read_file]}")
	write("tester.yaml", "role: tester\nsandbox: {default: 1}\ntools: {allow: [run_tests]}")
	checker, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, tool string
		allow      bool
	}{
		{"coder", "read_file", true},
		{"tester", "run_tests", true},
		{"tester", "read_file", false},
		{"unknown", "run_tests", false},
	} {
		if d := checker.CheckTool("a-1", tc.role, tc.tool, nil); d.Allow != tc.allow {
			t.Errorf("%s/%s: %+v", tc.role, tc.tool, d)
		}
	}
	if got := checker.Roles(); !slices.Equal(got, []string{"coder", "tester"}) {
		t.Errorf("Roles() = %v", got)
	}
	for _, invalid := range []string{"role: coder\nsandbox: {default: 1}", "role: extra", "[", "tools: {}", ""} {
		write("extra.yaml", invalid)
		if checker, err := LoadDir(dir); err == nil || checker != nil {
			t.Errorf("应拒绝整批加载：%q", invalid)
		}
	}
}
