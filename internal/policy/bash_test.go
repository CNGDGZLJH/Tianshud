package policy

import (
	"context"
	"errors"
	"slices"
	"testing"

	"tianshu/internal/sandbox"
)

func TestBuildBash(t *testing.T) {
	coder := &Capability{Role: "coder"}
	coder.FS.RW = []string{"/work/repo/src", "/tmp"}
	coder.FS.Never = []string{"**/.git", "**/.env", "~/.ssh", "/etc/shadow", "**/a/b"}
	tester := &Capability{Role: "tester"}
	tester.FS.RO = []string{"/work/repo"}

	// M1 白名单命令照旧交给工作区执行器。
	s, err := BuildBash(coder, map[string]any{"cmd": "git diff"})
	if err != nil || !slices.Equal(s.Cmd, []string{"diff"}) {
		t.Fatalf("白名单命令：%v %v", s.Cmd, err)
	}
	s, err = BuildBash(coder, map[string]any{"cmd": "pytest -q tests/"})
	if err != nil || !slices.Equal(s.Cmd, []string{"bash", "pytest -q tests/", "rw"}) || !slices.Equal(s.Hide, []string{".git", ".env"}) ||
		!slices.Equal(s.HidePaths, []string{"/etc/shadow"}) {
		t.Fatalf("通用命令（可写）：%+v %v", s, err)
	}
	s, err = BuildBash(tester, map[string]any{"cmd": "ls"})
	if err != nil || !slices.Equal(s.Cmd, []string{"bash", "ls", "ro"}) {
		t.Fatalf("通用命令（只读）：%+v %v", s, err)
	}
	for _, bad := range []map[string]any{{}, {"cmd": 1}, {"cmd": "  "}, {"cmd": "a\x00b"}, {"cmd": "ls", "x": 1}} {
		if _, err := BuildBash(coder, bad); !errors.Is(err, ErrToolArgs) {
			t.Errorf("%v 应判为参数无效：%v", bad, err)
		}
	}
}

type dirCheckpointRunner struct{ snapshotRecorder }

func (*dirCheckpointRunner) DirCheckpoint() {}

func TestSnapshotOnL1DirCheckpoint(t *testing.T) {
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	c := p.roles["coder"]
	c.Sandbox.ByTool["bash"] = int(sandbox.L1)
	defer func() { c.Sandbox.ByTool["bash"] = int(sandbox.L3) }()
	r := &dirCheckpointRunner{snapshotRecorder{recordingRunner: recordingRunner{level: sandbox.L1}}}
	x := Executor{Policies: p, Runners: []sandbox.Runner{r}, Tools: map[string]ToolBuilder{"bash": BuildBash}}
	res, err := x.RunTool(context.Background(), "a-1", "coder", "bash", map[string]any{"cmd": "make test"})
	if err != nil || res.SnapshotDir == "" || len(r.protected) != 1 || len(r.calls) != 0 {
		t.Fatalf("带目录检查点的 L1 应执行前快照：%v %+v", err, r)
	}
	if s := r.protected[0]; s.Level != sandbox.L1 || s.Policy != "coder" || s.Cmd[0] != "bash" {
		t.Fatalf("错误的执行目标：%+v", s)
	}
}
