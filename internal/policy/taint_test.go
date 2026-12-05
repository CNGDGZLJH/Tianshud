package policy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tianshu/internal/sandbox"
)

type okRunner struct{}

func (okRunner) Level() sandbox.Level { return sandbox.L1 }
func (okRunner) Run(context.Context, sandbox.Spec) (sandbox.Result, error) {
	return sandbox.Result{Stdout: []byte("ok")}, nil
}

func TestTaintApproval(t *testing.T) {
	dir := t.TempDir()
	yaml := "role: coder\nsandbox: {default: 1}\ntools: {allow: [read_file, bash]}\ntaint: {approve_if_tainted: [bash]}\n"
	if err := os.WriteFile(filepath.Join(dir, "coder.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	build := func(*Capability, map[string]any) (sandbox.Spec, error) { return sandbox.Spec{Cmd: []string{"x"}}, nil }
	tainted := map[string]bool{"dirty": true}
	e := Executor{Policies: d, Tools: map[string]ToolBuilder{"bash": build, "read_file": build},
		Runners: []sandbox.Runner{okRunner{}}}
	ctx := context.Background()
	// 开关关闭（Tainted 为 nil）：有污点也照常执行。
	if _, err := e.RunTool(ctx, "dirty", "coder", "bash", nil); err != nil {
		t.Fatalf("开关关闭时不应拦截：%v", err)
	}
	e.Tainted = func(agent string) bool { return tainted[agent] }
	if _, err := e.RunTool(ctx, "dirty", "coder", "bash", nil); !errors.Is(err, ErrApprovalRequired) || errors.Is(err, ErrToolDenied) {
		t.Fatalf("有污点时 bash 应要求审批：%v", err)
	}
	if _, err := e.RunTool(ctx, "dirty", "coder", "read_file", nil); err != nil {
		t.Fatalf("不在 approve_if_tainted 里的工具不受影响：%v", err)
	}
	if _, err := e.RunTool(ctx, "clean", "coder", "bash", nil); err != nil {
		t.Fatalf("视图干净时照常执行：%v", err)
	}
	if _, err := e.RunTool(ctx, "dirty", "coder", "git_push", nil); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("能力表拒绝优先于污点检查：%v", err)
	}
}
