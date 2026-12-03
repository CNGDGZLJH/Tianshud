package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// workdirFixture 建一个工作目录：普通文件、子目录、.git、指向外面的符号链接、硬链接、FIFO。
func workdirFixture(t *testing.T) (dir, outside string) {
	t.Helper()
	dir, outside = t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { // 不受测试机 umask 影响
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"data.csv": "a,b\n1,2\n", "src/lib.py": "one\ndef f():\n", ".git/config": "secret\n",
		"src/deep/x.py": "def f():\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "id_rsa")
	if err := os.WriteFile(secret, []byte("KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{secret, "key.txt"}, {outside, "escape"}} {
		if err := os.Symlink(link[0], filepath.Join(dir, link[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, "data.csv"), filepath.Join(dir, "hard.csv")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, outside
}

// canRead 模拟能力表：/work/repo 下都可读，.git 不可读。
func canRead(_, name string) bool {
	return !slices.Contains(strings.Split(name, "/"), ".git")
}

func TestWorkdirInput(t *testing.T) {
	dir, _ := workdirFixture(t)
	r := ReadFileRunner{CanRead: canRead, Workdir: func(agent string) (string, error) {
		if agent == "a" {
			return dir, nil
		}
		return "", nil
	}}
	f, err := r.workdirInput("a", "src/lib.py")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	for _, name := range []string{"key.txt", "escape/id_rsa", "../x", "hard.csv", "pipe", "missing", "src"} {
		if f, err := r.workdirInput("a", name); !errors.Is(err, ErrInputNotAssigned) {
			if f != nil {
				_ = f.Close()
			}
			t.Errorf("%s 应判为未分配，得到 %v", name, err)
		}
	}
	if _, err := r.workdirInput("b", "data.csv"); !errors.Is(err, ErrInputNotAssigned) {
		t.Errorf("没有工作目录的 Agent 应判为未分配：%v", err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workdirInput("a", "data.csv"); !errors.Is(err, ErrInputNotAssigned) {
		t.Errorf("他人可写的工作目录不可信：%v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	r.Workdir = func(string) (string, error) { return link, nil }
	if _, err := r.workdirInput("a", "data.csv"); !errors.Is(err, ErrInputNotAssigned) {
		t.Errorf("工作目录本身是符号链接时应拒绝：%v", err)
	}
	r.Workdir = func(string) (string, error) { return "", errors.New("没有这个 Agent") }
	if _, err := r.workdirInput("a", "data.csv"); err == nil {
		t.Error("查不到 Agent 时应报错")
	}
}

func TestWorkdirNames(t *testing.T) {
	dir, _ := workdirFixture(t)
	r := ReadFileRunner{CanRead: canRead, Workdir: func(string) (string, error) { return dir, nil }}
	s := Spec{Level: L1, Agent: "a", Policy: "planner"}
	names, err := r.inputNames(context.Background(), s)
	want := []string{"data.csv", "hard.csv", "src/deep/x.py", "src/lib.py"}
	if err != nil || !slices.Equal(names, want) {
		t.Fatalf("列出 %v, %v；想要 %v（不含 .git、符号链接、FIFO）", names, err, want)
	}
	// 有 -tool-input 分配的 Agent 只看分配表，不看工作目录。
	f, err := os.Open(filepath.Join(dir, "data.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r.Inputs = map[string]map[string]*os.File{"a": {"only.csv": f}}
	if names, err := r.inputNames(context.Background(), s); err != nil || !slices.Equal(names, []string{"only.csv"}) {
		t.Fatalf("分配表优先：%v, %v", names, err)
	}
	if _, err := r.Run(context.Background(), Spec{Level: L1, Agent: "a", Policy: "planner", Cmd: []string{"read_file", "data.csv"}}); !errors.Is(err, ErrInputNotAssigned) {
		t.Fatalf("有分配表时不能读工作目录里未分配的文件：%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.Inputs = nil
	if _, err := r.inputNames(ctx, s); err == nil {
		t.Fatal("取消后应停止遍历")
	}
}

// 真正起 bubblewrap 读取和搜索工作目录里的文件。
func TestWorkdirReadAndGrepBwrap(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设 TIANSHU_TEST_BWRAP=1 才起 bubblewrap")
	}
	dir, _ := workdirFixture(t)
	r := ReadFileRunner{CanRead: canRead, Workdir: func(string) (string, error) { return dir, nil }}
	ctx := context.Background()
	res, err := r.Run(ctx, Spec{Level: L1, Agent: "a", Policy: "planner", Cmd: []string{"read_file", "src/lib.py"}})
	if err != nil || string(res.Stdout) != "one\ndef f():\n" {
		t.Fatalf("读取 %q, %v", res.Stdout, err)
	}
	res, err = r.Run(ctx, Spec{Level: L1, Agent: "a", Policy: "planner", Cmd: []string{"grep", "src", "def f"}})
	if err != nil || string(res.Stdout) != "src/deep/x.py:1:def f():\nsrc/lib.py:2:def f():\n" {
		t.Fatalf("搜索 %q, %v", res.Stdout, err)
	}
	res, err = r.Run(ctx, Spec{Level: L1, Agent: "a", Policy: "planner", Cmd: []string{"list_dir", "."}})
	if err != nil || string(res.Stdout) != "data.csv\nhard.csv\nsrc/\n" {
		t.Fatalf("列目录 %q, %v", res.Stdout, err)
	}
}
