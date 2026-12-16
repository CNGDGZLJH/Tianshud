package policy

import (
	"context"
	"errors"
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
	ex := Executor{Policies: policies, Tools: map[string]ToolBuilder{"bash": BuildBash, "grep": BuildGrep, "read_file": BuildReadFile}, Runners: []sandbox.Runner{runner}}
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
	// 读不存在的文件：交回 head 的报错和退出码（和 analyst、B0 一样），不报 500
	if res, err := ex.RunTool(context.Background(), "a", "planner", "read_file", map[string]any{"path": "nope.py"}); err != nil || res.ExitCode != 1 ||
		!strings.Contains(string(res.Stdout), "No such file or directory") || !strings.Contains(string(res.Stdout), "[退出码 1]") {
		t.Fatalf("read_file 读不存在的文件：%q %d %v", res.Stdout, res.ExitCode, err)
	}
	// grep 不存在的路径（退出码 2）：同样交回报错和退出码（12.16 E2）；没有匹配（退出码 1）照旧不算失败
	if res, err := ex.RunTool(context.Background(), "a", "planner", "grep", map[string]any{"pattern": "value", "path": "naturalsize"}); err != nil || res.ExitCode != 2 ||
		!strings.Contains(string(res.Stdout), "No such file or directory") || !strings.Contains(string(res.Stdout), "[退出码 2]") {
		t.Fatalf("grep 不存在的路径：%q %d %v", res.Stdout, res.ExitCode, err)
	}
	if res, err := ex.RunTool(context.Background(), "a", "planner", "grep", map[string]any{"pattern": "没有这个词", "path": "."}); err != nil || res.ExitCode != 0 {
		t.Fatalf("grep 没有匹配：%q %d %v", res.Stdout, res.ExitCode, err)
	}
	patch := "git apply <<'EOF'\n--- a/humanize/demo.py\n+++ b/humanize/demo.py\n@@ -1 +1 @@\n-value = 1\n+value = 2\nEOF"
	call("coder", "bash", map[string]any{"cmd": patch})
	if out := call("coder", "bash", map[string]any{"cmd": "git diff"}); !strings.Contains(out, "+value = 2") {
		t.Fatal(out)
	}
	call("tester", "bash", map[string]any{"cmd": "python3 - <<'EOF'\nfrom humanize.demo import value\nassert value == 2\ntry:\n open('humanize/demo.py','w')\nexcept OSError:\n pass\nelse:\n raise AssertionError('writable')\nEOF"})
	// tester 的补丁命令不在它的白名单里，走只读的通用 bash：命令失败，文件不变。
	res, err := ex.RunTool(context.Background(), "a", "tester", "bash", map[string]any{"cmd": strings.ReplaceAll(patch, "value = 2", "value = 3")})
	if err != nil || res.ExitCode == 0 {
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
	// 测试没过、补丁打不上：不算执行失败，按非零退出码返回输出，调用方能把日志交出去。
	res, err = ex.RunTool(context.Background(), "a", "tester", "bash", map[string]any{"cmd": "python3 - <<'EOF'\nfrom humanize.demo import value\nassert value == 3, 'value is %d' % value\nEOF"})
	if err != nil || res.ExitCode != 1 || !strings.Contains(string(res.Stdout), "value is 4") {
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
	// 脚本出错时不算执行器故障：退出码和报错交回给模型，好让它改代码
	if res, err = bash("print(1)\nfor x in [1]: if x: pass"); err != nil || res.ExitCode == 0 || !strings.Contains(string(res.Stdout), "SyntaxError") ||
		!strings.Contains(string(res.Stdout), "[退出码 1]") {
		t.Fatalf("脚本失败应返回退出码和报错：%q %d %v", res.Stdout, res.ExitCode, err)
	}
	// read_file 能读数据文件
	if res, err = ex.RunTool(context.Background(), "a", "analyst", "read_file", map[string]any{"path": "penguins.csv"}); err != nil || string(res.Stdout) != csv {
		t.Fatalf("read_file：%q %v", res.Stdout, err)
	}
	// 读不存在的文件：报错原文和退出码交回给模型（和 B0 的 hosttools 一字不差），不报 500
	if res, err = ex.RunTool(context.Background(), "a", "analyst", "read_file", map[string]any{"path": "inst/x.csv"}); err != nil || res.ExitCode != 1 ||
		string(res.Stdout) != "head: cannot open 'inst/x.csv' for reading: No such file or directory\n\n[退出码 1]\n" {
		t.Fatalf("read_file 读不存在的文件：%q %d %v", res.Stdout, res.ExitCode, err)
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
