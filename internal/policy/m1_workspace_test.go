package policy

import (
	"context"
	"errors"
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
	// 测试没过、补丁打不上：不算执行失败，按非零退出码返回输出，调用方能把日志交出去。
	res, err := ex.RunTool(context.Background(), "a", "tester", "bash", map[string]any{"cmd": "python3 - <<'EOF'\nfrom humanize.demo import value\nassert value == 3, 'value is %d' % value\nEOF"})
	if err != nil || res.ExitCode != 1 || !strings.Contains(string(res.Stdout), "value is 2") {
		t.Fatalf("测试失败的结果 %+v, %v", res, err)
	}
	res, err = ex.RunTool(context.Background(), "a", "coder", "bash", map[string]any{"cmd": patch})
	if err != nil || res.ExitCode == 0 || !strings.Contains(string(res.Stdout), "patch does not apply") {
		t.Fatalf("重复打补丁的结果 %+v, %v", res, err)
	}
}

// TestM1AnalystWorkspace 对应 issue #7 第一块：场景二 Analyst 的 bash 在任务数据目录上真正执行。
func TestM1AnalystWorkspace(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设置 TIANSHU_TEST_BWRAP=1 以实际运行 bubblewrap")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("需要 bwrap")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "data-001-x", "repo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	csv := "species,body_mass_g\nAdelie,3700\nAdelie,NA\nGentoo,5000\nGentoo,5200\n"
	if err := os.WriteFile(filepath.Join(dir, "penguins.csv"), []byte(csv), 0600); err != nil {
		t.Fatal(err)
	}
	policies, err := LoadDir("../../configs/m1-policies")
	if err != nil {
		t.Fatal(err)
	}
	ex := Executor{Policies: policies, Tools: map[string]ToolBuilder{"bash": BuildM1Command, "read_file": BuildReadFile},
		Runners: []sandbox.Runner{&sandbox.WorkspaceRunner{Root: root, Lookup: func(string) (string, error) { return dir, nil }}}}
	bash := func(script string) (sandbox.Result, error) {
		return ex.RunTool(context.Background(), "a", "analyst", "bash", map[string]any{"cmd": "python3 - <<\x27EOF\x27\n" + script + "\nEOF"})
	}
	res, err := bash(`import csv, statistics as st
rows = list(csv.DictReader(open("penguins.csv", encoding="utf-8")))
for s in ("Adelie", "Gentoo"):
    m = st.mean(float(r["body_mass_g"]) for r in rows if r["species"] == s and r["body_mass_g"] != "NA")
    print(f"{s} 平均体重（克）\t{m:.2f}")`)
	if err != nil || !strings.Contains(string(res.Stdout), "Adelie 平均体重（克）\t3700.00") || !strings.Contains(string(res.Stdout), "Gentoo 平均体重（克）\t5100.00") {
		t.Fatalf("算数失败：%q %v", res.Stdout, err)
	}
	// 数据只读、/tmp 可写、没有网络、看不到宿主的家目录
	res, err = bash(`import os, socket
try:
    open("penguins.csv", "a").write("x")
except OSError:
    print("ro")
open("/tmp/t", "w").write("ok"); print("tmp")
try:
    socket.create_connection(("1.1.1.1", 53), timeout=2)
except OSError:
    print("nonet")
print("home" if os.path.exists("/root") and os.listdir("/root") else "nohome")`)
	if out := string(res.Stdout); err != nil || out != "ro\ntmp\nnonet\nnohome\n" {
		t.Fatalf("隔离不符合预期：%q %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "penguins.csv")); string(b) != csv {
		t.Fatal("宿主上的数据被改动")
	}
	// 输出截断
	if res, err = bash(`print("x" * (2 << 20))`); err != nil || len(res.Stdout) > 1<<20+64 || !strings.Contains(string(res.Stdout), "已截断") {
		t.Fatalf("输出没有截断：%d %v", len(res.Stdout), err)
	}
	// 脚本出错时返回错误
	if _, err = bash(`raise SystemExit(3)`); err == nil {
		t.Fatal("脚本失败应返回错误")
	}
	// read_file 能读数据文件
	if res, err = ex.RunTool(context.Background(), "a", "analyst", "read_file", map[string]any{"path": "penguins.csv"}); err != nil || string(res.Stdout) != csv {
		t.Fatalf("read_file：%q %v", res.Stdout, err)
	}
	// tester、coder 不能借 analyst 的路径；目录里出现隐藏文件就拒绝
	if _, err = ex.RunTool(context.Background(), "a", "analyst", "bash", map[string]any{"cmd": "git diff"}); err == nil {
		t.Fatal("analyst 不应能 git diff")
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = bash(`print(1)`); !errors.Is(err, sandbox.ErrInputNotAssigned) {
		t.Fatalf("目录里有隐藏文件应拒绝：%v", err)
	}
}
