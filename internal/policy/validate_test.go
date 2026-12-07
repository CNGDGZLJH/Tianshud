package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 第 8 章验收第 1 条：policies/ 下 Planner、Coder、Tester、Reviewer（及场景二合入后的 Analyst 等）
// 每份能力表都要通过完整校验，tianshud 启动时才能全部加载。
func TestRepoPoliciesValidate(t *testing.T) {
	for _, dir := range []string{"../../policies", "../../configs/m1-policies"} {
		d, err := LoadDir(dir)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		for _, role := range []string{"planner", "coder", "tester", "reviewer"} {
			if d.roles[role] == nil {
				t.Errorf("%s 缺少 %s 的能力表", dir, role)
			}
		}
	}
}

func TestValidateRejects(t *testing.T) {
	const base = "role: coder\nsandbox:\n  default: 1\n"
	for _, tc := range []struct{ name, yaml, want string }{
		{"未知字段", base + "tools: {alow: [read_file]}\n", "alow"},
		{"顶层拼错", base + "sandbx: {default: 1}\n", "sandbx"},
		{"缺少默认级别", "role: coder\ntools: {allow: [read_file]}\n", "sandbox.default"},
		{"默认级别越界", "role: coder\nsandbox: {default: 4}\n", "sandbox.default"},
		{"按工具级别越界", base + "  by_tool: {bash: 0}\ntools: {allow: [bash]}\n", "by_tool"},
		{"按工具指定了没允许的工具", base + "  by_tool: {bash: 3}\ntools: {allow: [read_file]}\n", "by_tool"},
		{"允许和禁止冲突", base + "tools: {allow: [bash], deny: [bash]}\n", "同时出现"},
		{"工具名重复", base + "tools: {allow: [bash, bash]}\n", "重复"},
		{"工具名非法", base + "tools: {allow: [Bash]}\n", "工具名"},
		{"快照工具不是 L3", base + "tools: {allow: [read_file], snapshot_before: [read_file]}\n", "L3"},
		{"快照工具没允许", base + "tools: {allow: [read_file], snapshot_before: [bash]}\n", "snapshot_before"},
		{"污点审批工具没允许", base + "tools: {allow: [read_file]}\ntaint: {approve_if_tainted: [bash]}\n", "approve_if_tainted"},
		{"内存写法错", base + "resources: {mem_max: 4 gigs}\n", "mem_max"},
		{"进程数为负", base + "resources: {pids_max: -1}\n", "pids_max"},
		{"相对路径", base + "fs: {ro: [work/repo]}\n", "绝对路径"},
		{"可写又禁止", base + "fs: {rw: [/tmp], never: [/tmp]}\n", "fs.never"},
		{"出网写成网址", base + "network: {egress: [\"https://pypi.org/simple\"]}\n", "egress"},
		{"审计取值", base + "audit: some\n", "audit"},
		{"角色名非法", "role: Coder\nsandbox: {default: 1}\n", "role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "coder.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if err == nil || c != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应拒绝并提到 %q，得到 %v", tc.want, err)
			}
		})
	}
	ok := base + "  by_tool: {bash: 3}\nresources: {mem_max: 4GiB, pids_max: 64}\n" +
		"tools: {allow: [read_file, bash], deny: [git_push], snapshot_before: [bash]}\n" +
		"fs: {ro: [/work/repo], rw: [/tmp], never: [\"~/.ssh\", \"**/.env\"]}\n" +
		"network: {egress: [pypi.org, \"10.0.0.1:8000\"]}\ntaint: {approve_if_tainted: [bash]}\naudit: deny_only\n"
	path := filepath.Join(t.TempDir(), "coder.yaml")
	if err := os.WriteFile(path, []byte(ok), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("合法的能力表被拒绝: %v", err)
	}
}
