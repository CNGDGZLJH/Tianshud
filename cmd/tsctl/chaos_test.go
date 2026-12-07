package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryEvent(t *testing.T) {
	text := "low 0\nhigh 0\nmax 12\noom 3\noom_kill 2\noom_group_kill 0\n"
	n, err := memoryEvent(text, "oom_kill")
	if err != nil || n != 2 {
		t.Fatalf("oom_kill = %d, %v", n, err)
	}
	if _, err := memoryEvent(text, "nope"); err == nil {
		t.Fatal("缺少的键应当报错")
	}
}

func TestOOMLimit(t *testing.T) {
	cases := map[int64]int64{0: 4096, 4096: 4096, 1 << 20: 512 << 10, 10001: 4096, 3 << 20: 1536 << 10}
	for in, want := range cases {
		if got := oomLimit(in); got != want {
			t.Errorf("oomLimit(%d) = %d，期望 %d", in, got, want)
		}
	}
}

func TestDaemonPID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	pid, err := daemonPID(sock)
	if err != nil || pid != os.Getpid() {
		t.Fatalf("daemonPID = %d, %v，期望本进程 %d", pid, err, os.Getpid())
	}
}

func TestTreeHash(t *testing.T) {
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "a", "x.py"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	h1, n, err := treeHash(d)
	if err != nil || n != 1 {
		t.Fatalf("treeHash: %d, %v", n, err)
	}
	if err := os.WriteFile(filepath.Join(d, "a", "x.py"), []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if h2, _, _ := treeHash(d); h2 == h1 {
		t.Fatal("内容变了指纹应当变")
	}
}

// TestChaosRmrfSandbox 真起 bubblewrap：rm -rf /work/* 之后宿主目录不变。
// 和其他 bwrap 用例一样，设 TIANSHU_TEST_BWRAP=1 才跑（Ubuntu 默认 AppArmor 不允许，#11）。
func TestChaosRmrfSandbox(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设 TIANSHU_TEST_BWRAP=1 才运行")
	}
	d := t.TempDir()
	for _, f := range []string{"repo/a.py", "repo/sub/b.py", "data.csv"} {
		p := filepath.Join(d, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before, n, err := treeHash(d)
	if err != nil || n != 3 {
		t.Fatal(n, err)
	}
	out, err := exec.Command("/usr/bin/bwrap", rmrfArgs(d)...).CombinedOutput()
	if err != nil {
		t.Fatalf("bwrap: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "Read-only file system") {
		t.Errorf("rm 应当因只读挂载失败，输出：%s", out)
	}
	if after, _, _ := treeHash(d); after != before {
		t.Fatal("宿主目录被改动了")
	}
}
