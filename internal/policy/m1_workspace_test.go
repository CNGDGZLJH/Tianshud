package policy

import (
	"context"
	"fmt"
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
	// 和 tianshud 的装配一致：白名单命令走工作区执行器，其余 bash 走通用 L1 执行器。
	lookup := func(string) (string, error) { return dir, nil }
	ws := &sandbox.WorkspaceRunner{Root: root, Lookup: lookup}
	runner := &sandbox.BashRunner{Root: root, Lookup: lookup, Next: ws, SnapshotRoot: t.TempDir()}
	ex := Executor{Policies: policies, Tools: map[string]ToolBuilder{"bash": BuildBash, "grep": BuildGrep}, Runners: []sandbox.Runner{runner}}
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
	// tester 的补丁命令不在它的白名单里，走只读的通用 bash：命令失败，文件不变。
	res, err := ex.RunTool(context.Background(), "a", "tester", "bash", map[string]any{"cmd": strings.ReplaceAll(patch, "value = 2", "value = 3")})
	if err != nil || res.CmdExit == 0 {
		t.Fatalf("tester can patch: %v %+v", err, res)
	}
	if b, _ := os.ReadFile(filepath.Join(pkg, "demo.py")); string(b) != "value = 2\n" {
		t.Fatalf("tester 改动了文件：%q", b)
	}
	// coder 的通用命令：能写，执行前有快照；删光工作目录会自动回滚。
	if out := call("coder", "bash", map[string]any{"cmd": "sed -i s/2/4/ humanize/demo.py && python3 -c 'from humanize.demo import value; print(value)'"}); !strings.Contains(out, "4") {
		t.Fatal(out)
	}
	for i := range 3 {
		if err := os.WriteFile(filepath.Join(pkg, fmt.Sprintf("m%d.py", i)), []byte("x = 1\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, err = ex.RunTool(context.Background(), "a", "coder", "bash", map[string]any{"cmd": "rm -rf /work/repo/*"})
	if err != nil || !res.RolledBack || res.SnapshotDir == "" {
		t.Fatalf("rm -rf 应回滚：%v %+v", err, res)
	}
	if b, _ := os.ReadFile(filepath.Join(pkg, "demo.py")); string(b) != "value = 4\n" {
		t.Fatalf("回滚后文件不对：%q", b)
	}
	if out := call("coder", "bash", map[string]any{"cmd": "git diff"}); !strings.Contains(out, "+value = 4") {
		t.Fatal(out)
	}
}
