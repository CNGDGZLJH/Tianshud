package sandbox

import (
	"os"
	"path/filepath"
	"testing"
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
