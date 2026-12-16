package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// newWorkspace 建 root/task/repo，里面放几个文件，返回 root 和 repo。
func newWorkspace(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "work")
	repo := filepath.Join(root, "task-1", "repo")
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"README.md", "pkg/a.py", "pkg/b.py", "pkg/c.py", "setup.py"} {
		if err := os.WriteFile(filepath.Join(repo, n), []byte("原文 "+n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, repo
}

func TestCheckpointRollback(t *testing.T) {
	root, repo := newWorkspace(t)
	r := &BashRunner{Root: root, SnapshotRoot: filepath.Join(t.TempDir(), "snap"), Keep: 2,
		Lookup: func(string) (string, error) { return repo, nil }}
	snap, err := r.checkpoint("a-1", repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, "pkg")); err != nil {
		t.Fatal(err)
	}
	if lost, total, bad := destructive(snap, repo, nil); !bad || lost != 3 || total != 5 {
		t.Fatalf("删掉 5 个里的 3 个应判为破坏性：lost=%d total=%d bad=%v", lost, total, bad)
	}
	if err := r.Rollback("a-2", snap); err == nil {
		t.Fatal("别的 Agent 不能用这份快照回滚")
	}
	if err := r.Rollback("a-1", snap); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(repo, "pkg", "b.py"))
	if err != nil || string(b) != "原文 pkg/b.py\n" {
		t.Fatalf("回滚后文件不对：%q %v", b, err)
	}
	if _, _, bad := destructive(snap, repo, nil); bad {
		t.Fatal("回滚后不应再判为破坏性")
	}
	for range 3 {
		if _, err := r.checkpoint("a-1", repo); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(r.SnapshotRoot, "a-1"))
	if len(entries) != 2 {
		t.Fatalf("只应保留 2 份快照，实际 %d", len(entries))
	}
}

func TestBashWorkdirChecks(t *testing.T) {
	root, repo := newWorkspace(t)
	dir := repo
	r := &BashRunner{Root: root, Lookup: func(string) (string, error) { return dir, nil }}
	if got, err := r.workdir("a-1"); err != nil || got != repo {
		t.Fatalf("合法工作目录被拒：%v", err)
	}
	for _, bad := range []string{root, filepath.Dir(root), "relative/repo", filepath.Join(root, "..", "x")} {
		dir = bad
		if _, err := r.workdir("a-1"); err == nil {
			t.Errorf("%s 不应通过", bad)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "task-1"), link); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(link, "repo")
	if _, err := r.workdir("a-1"); err == nil {
		t.Error("经符号链接的工作目录不应通过")
	}
	if err := os.Chmod(filepath.Join(root, "task-1"), 0o777); err != nil {
		t.Fatal(err)
	}
	dir = repo
	if _, err := r.workdir("a-1"); err == nil {
		t.Error("路径上有其他人可写的目录时不应通过")
	}
}

// 子目录里盖住的 .git、fs.never 的绝对路径目录，沙箱里的命令碰不到，判定时不能算进去：
// 否则它们文件一多，删光看得见的文件也到不了一半，回滚不触发（12.16 补审）。
func TestDestructiveIgnoresHidden(t *testing.T) {
	root, repo := newWorkspace(t)
	r := &BashRunner{Root: root, SnapshotRoot: filepath.Join(t.TempDir(), "snap"),
		Lookup: func(string) (string, error) { return repo, nil }}
	for _, d := range []string{"vendor/lib/.git/objects", "data"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		for _, d := range []string{"vendor/lib/.git/objects", "data"} {
			if err := os.WriteFile(filepath.Join(repo, d, fmt.Sprintf("f%d", i)), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	hide := hiddenEntries(repo, []string{".git"}, []string{filepath.Join(repo, "data")})
	if !slices.Equal(hide, []string{"data", "vendor/lib/.git"}) {
		t.Fatalf("hiddenEntries = %v", hide)
	}
	snap, err := r.checkpoint("a-1", repo)
	if err != nil {
		t.Fatal(err)
	}
	// 沙箱里的 rm -rf ./* 删掉看得见的 5 个文件；盖住的两处在宿主上原样留着
	for _, n := range []string{"README.md", "setup.py", "pkg"} {
		if err := os.RemoveAll(filepath.Join(repo, n)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, bad := destructive(snap, repo, []string{".git"}); bad {
		t.Fatal("旧的判定（只跳过顶层名字）应当漏判，用来说明这个缺陷")
	}
	if lost, total, bad := destructive(snap, repo, hide); !bad || lost != 5 || total != 5 {
		t.Fatalf("删光看得见的 5 个文件应判为破坏性：lost=%d total=%d bad=%v", lost, total, bad)
	}
	if _, total, bad := destructive(snap, repo, []string{"."}); bad || total != 0 {
		t.Fatalf("整个工作目录被盖住时不判：total=%d bad=%v", total, bad)
	}
}

// blockingRunner 记下谁进来了；gate 里有 Agent 的通道时，等通道关了才返回。
type blockingRunner struct {
	entered chan string
	gate    map[string]chan struct{}
}

func (blockingRunner) Level() Level { return L1 }
func (b blockingRunner) Run(_ context.Context, s Spec) (Result, error) {
	b.entered <- s.Agent
	if g := b.gate[s.Agent]; g != nil {
		<-g
	}
	return Result{}, nil
}

// 同一任务的 Coder 和 Tester 共用工作目录：Coder 带检查点的调用（打快照、执行、判定、回滚）期间，
// Tester 的执行要等它结束；没有检查点的调用之间照旧并行（12.16 补审）。
func TestWorkdirLockAcrossAgents(t *testing.T) {
	root, repo := newWorkspace(t)
	release := make(chan struct{})
	next := blockingRunner{entered: make(chan string, 4), gate: map[string]chan struct{}{"coder": release}}
	r := &BashRunner{Root: root, SnapshotRoot: filepath.Join(t.TempDir(), "snap"), Next: next,
		Lookup: func(string) (string, error) { return repo, nil }}
	ctx := context.Background()
	m1 := Spec{Cmd: []string{"apply", "patch"}, Level: L1}
	coderDone := make(chan error, 1)
	go func() {
		s := m1
		s.Agent = "coder"
		_, err := r.RunWithSnapshot(ctx, s)
		coderDone <- err
	}()
	if got := <-next.entered; got != "coder" {
		t.Fatalf("先进来的应当是 coder，实际 %s", got)
	}
	testerDone := make(chan error, 1)
	go func() {
		s := m1
		s.Agent = "tester"
		_, err := r.Run(ctx, s)
		testerDone <- err
	}()
	select {
	case got := <-next.entered:
		t.Fatalf("coder 的检查点调用没结束，%s 不应进入同一工作目录", got)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-coderDone; err != nil {
		t.Fatal(err)
	}
	if got := <-next.entered; got != "tester" {
		t.Fatalf("coder 结束后应轮到 tester，实际 %s", got)
	}
	if err := <-testerDone; err != nil {
		t.Fatal(err)
	}
	// 两个普通调用可以同时在里面
	hold := make(chan struct{})
	next.gate["tester"], next.gate["analyst"] = hold, hold
	for _, a := range []string{"tester", "analyst"} {
		go func() {
			s := m1
			s.Agent = a
			_, _ = r.Run(ctx, s)
		}()
	}
	for range 2 {
		select {
		case <-next.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("普通调用之间不应互相等待")
		}
	}
	close(hold)
}
