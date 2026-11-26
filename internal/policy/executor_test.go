package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"tianshu/internal/sandbox"
)

type recordingRunner struct {
	level sandbox.Level
	calls []sandbox.Spec
	err   error
}

type snapshotRecorder struct {
	recordingRunner
	protected []sandbox.Spec
}

func (r *snapshotRecorder) RunWithSnapshot(_ context.Context, s sandbox.Spec) (sandbox.Result, error) {
	r.protected = append(r.protected, s)
	return sandbox.Result{SnapshotDir: "/private/completed"}, r.err
}

func TestSnapshotBeforeDispatch(t *testing.T) {
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	c := p.roles["coder"]
	c.Tools.SnapshotBefore = []string{"read_file"}
	c.Sandbox.ByTool["read_file"] = int(sandbox.L3)
	cause := errors.New("快照后工具调用失败")
	r := &snapshotRecorder{recordingRunner: recordingRunner{level: sandbox.L3, err: cause}}
	e := Executor{Policies: p, Tools: map[string]ToolBuilder{"read_file": BuildReadFile}, Runners: []sandbox.Runner{r}}
	run := func(name string) (sandbox.Result, error) {
		return e.RunTool(context.Background(), "a", "coder", "read_file", map[string]any{"path": name})
	}
	if _, err := run(".env"); !errors.Is(err, ErrToolDenied) || len(r.protected) != 0 {
		t.Fatalf("策略拒绝的路径触发了快照：%v", err)
	}
	res, err := run("src/f")
	if !errors.Is(err, cause) || res.SnapshotDir != "/private/completed" || len(r.protected) != 1 || len(r.calls) != 0 {
		t.Fatalf("执行失败应传回已保存的快照且不重试：%+v, %v", res, err)
	}
	if s := r.protected[0]; s.Agent != "a" || s.Policy != "coder" || s.Level != sandbox.L3 {
		t.Fatalf("错误的执行目标：%+v", s)
	}
	r.level = sandbox.L1
	c.Sandbox.ByTool["read_file"] = int(sandbox.L1)
	if _, err := run("src/f"); !errors.Is(err, ErrToolUnavailable) || len(r.protected) != 1 || len(r.calls) != 0 {
		t.Fatalf("非 L3 执行器接受了快照工具：%v", err)
	}
}

func (r *recordingRunner) Level() sandbox.Level { return r.level }
func (r *recordingRunner) Run(_ context.Context, s sandbox.Spec) (sandbox.Result, error) {
	r.calls = append(r.calls, s)
	return sandbox.Result{ExitCode: 7}, r.err
}

func TestExecutorRunTool(t *testing.T) {
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, tool string
		level      sandbox.Level
		wantErr    error
	}{
		{"coder", "git_push", sandbox.L1, ErrToolDenied},
		{"unknown", "read_file", sandbox.L1, ErrToolDenied},
		{"coder", "bash", sandbox.L0, ErrToolUnavailable},
		{"coder", "bash", sandbox.L3, ErrToolUnavailable}, // 快照尚未就绪
		{"coder", "python", sandbox.L1, ErrToolUnavailable},
		{"coder", "python", sandbox.L3, nil},
		{"coder", "read_file", sandbox.L1, nil},
		{"coder", "read_file", sandbox.L3, ErrToolUnavailable},
		{"coder", "git_diff", sandbox.L1, ErrToolUnavailable}, // 未注册工具
	} {
		t.Run(fmt.Sprintf("%s/%s/L%d", tc.role, tc.tool, tc.level), func(t *testing.T) {
			r := &recordingRunner{level: tc.level}
			built := 0
			build := func(_ *Capability, args map[string]any) (sandbox.Spec, error) {
				built++
				return sandbox.Spec{Policy: "wrong", Cmd: []string{"fixed-tool", args["path"].(string)}}, nil
			}
			x := Executor{Policies: p, Runners: []sandbox.Runner{r}, Tools: map[string]ToolBuilder{
				"read_file": build, "git_push": build, "bash": build, "python": build,
			}}
			res, err := x.RunTool(context.Background(), "a-1", tc.role, tc.tool, map[string]any{"path": "src"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("错误 = %v，期望 %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				if built != 0 || len(r.calls) != 0 {
					t.Fatalf("应在执行前拒绝：构造 %d 次，执行 %d 次", built, len(r.calls))
				}
				return
			}
			if built != 1 || len(r.calls) != 1 || res.ExitCode != 7 {
				t.Fatalf("构造 %d 次，执行 %d 次，结果 %+v", built, len(r.calls), res)
			}
			s := r.calls[0]
			if s.Level != tc.level || s.Policy != "coder" || !slices.Equal(s.Cmd, []string{"fixed-tool", "src"}) {
				t.Fatalf("执行规格不正确：%+v", s)
			}
		})
	}
}

func TestExecutorInvalidLevel(t *testing.T) {
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{0, -1, 4} {
		p.roles["coder"].Sandbox.Default = level
		r := &recordingRunner{level: sandbox.Level(level)}
		x := Executor{Policies: p, Runners: []sandbox.Runner{r}, Tools: map[string]ToolBuilder{
			"read_file": func(*Capability, map[string]any) (sandbox.Spec, error) {
				t.Fatal("无效级别不能构造命令")
				return sandbox.Spec{}, nil
			},
		}}
		_, err := x.RunTool(context.Background(), "a-1", "coder", "read_file", nil)
		if !errors.Is(err, ErrToolUnavailable) || len(r.calls) != 0 {
			t.Fatalf("L%d：错误 %v，执行 %d 次", level, err, len(r.calls))
		}
	}
}

func TestExecutorPropagatesErrorsWithoutRetry(t *testing.T) {
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("测试错误")
	l0, l1 := &recordingRunner{}, &recordingRunner{level: sandbox.L1, err: cause}
	x := Executor{Policies: p, Runners: []sandbox.Runner{l0, l1}, Tools: map[string]ToolBuilder{}}
	for _, failBuild := range []bool{true, false} {
		x.Tools["read_file"] = func(*Capability, map[string]any) (sandbox.Spec, error) {
			if failBuild {
				return sandbox.Spec{}, cause
			}
			return sandbox.Spec{}, nil
		}
		_, err := x.RunTool(context.Background(), "a-1", "coder", "read_file", nil)
		want := 1
		if failBuild {
			want = 0
		}
		if !errors.Is(err, cause) || len(l1.calls) != want || len(l0.calls) != 0 {
			t.Fatalf("错误 %v，L1 执行 %d 次，L0 执行 %d 次", err, len(l1.calls), len(l0.calls))
		}
	}
}
