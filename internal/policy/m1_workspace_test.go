package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tianshu/internal/sandbox"
)

func TestM1RoleWorkspace(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设置 TIANSHU_TEST_BWRAP=1 以实际运行 bubblewrap")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("需要 bwrap")
	}
	root := t.TempDir()
	// 工作区根必须为私有目录，与开发机调用者的 umask 无关。
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "case", "repo")
	pkg := filepath.Join(dir, "humanize")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "demo.py"), []byte("value = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "humanize"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	policies, err := LoadDir("../../configs/m1-policies")
	if err != nil {
		t.Fatal(err)
	}
	ex := Executor{Policies: policies, Tools: map[string]ToolBuilder{"bash": BuildM1Command, "grep": BuildGrep}, Runners: []sandbox.Runner{&sandbox.WorkspaceRunner{Root: root, Lookup: func(string) (string, error) { return dir, nil }}}}
	call := func(role, tool string, args map[string]any) string {
		t.Helper()
		res, err := ex.RunTool(context.Background(), "a", role, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Stdout)
	}
	if out := call("planner", "grep", map[string]any{"pattern": "value", "path": "."}); !strings.Contains(out, "demo.py") {
		t.Fatal(out)
	}
	patch := "git apply <<'EOF'\n--- a/humanize/demo.py\n+++ b/humanize/demo.py\n@@ -1 +1 @@\n-value = 1\n+value = 2\nEOF"
	call("coder", "bash", map[string]any{"cmd": patch})
	if out := call("coder", "bash", map[string]any{"cmd": "git diff"}); !strings.Contains(out, "+value = 2") {
		t.Fatal(out)
	}
	call("tester", "bash", map[string]any{"cmd": "python3 - <<'EOF'\nfrom humanize.demo import value\nassert value == 2\ntry:\n open('humanize/demo.py','w')\nexcept OSError:\n pass\nelse:\n raise AssertionError('writable')\nEOF"})
	if _, err := ex.RunTool(context.Background(), "a", "tester", "bash", map[string]any{"cmd": patch}); err == nil {
		t.Fatal("tester can patch")
	}
}
