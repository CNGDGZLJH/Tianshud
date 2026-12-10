package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBashL1Acceptance 是规划书第 5 章 L1 的两条验收标准，真起 bwrap。
// 在 openEuler 上：TIANSHU_TEST_BWRAP=1 go test -count=1 -v ./internal/sandbox -run TestBashL1
// 以 root 运行时还会测工具 cgroup 的内存上限和 OOM 计数。
func TestBashL1Acceptance(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设 TIANSHU_TEST_BWRAP=1 才真起 bwrap（Ubuntu 默认的 AppArmor 不允许普通用户建网络命名空间，#11）")
	}
	root, repo := newWorkspace(t)
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 一份假的私钥，放在工作目录外面（模拟宿主的 ~/.ssh）。
	home := t.TempDir()
	key := filepath.Join(home, ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("-----BEGIN FAKE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var recs []BashRecord
	r := &BashRunner{
		Root: root, Lookup: func(string) (string, error) { return repo, nil },
		SnapshotRoot: filepath.Join(t.TempDir(), "snap"), OutputMax: 4096,
		Record: func(rec BashRecord) { recs = append(recs, rec) },
	}
	if os.Geteuid() == 0 {
		// 和正式部署一样：父组（生产是 /sys/fs/cgroup/tianshu）先打开 memory、pids 控制器。
		parent := "/sys/fs/cgroup/tianshu-test"
		r.CgroupParent = filepath.Join(parent, "tools")
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(r.CgroupParent); _ = os.Remove(parent) })
		for _, dir := range []string{"/sys/fs/cgroup", parent} {
			if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+memory +pids"), 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(cmd, mode string, snapshot bool) Result {
		t.Helper()
		s := Spec{Agent: "a-1", Level: L1, Policy: "coder", Cmd: []string{"bash", cmd, mode}, Hide: []string{".git"}, Timeout: 20 * time.Second}
		f := r.Run
		if snapshot {
			f = r.RunWithSnapshot
		}
		res, err := f(context.Background(), s)
		if err != nil {
			t.Fatalf("%s：%v", cmd, err)
		}
		t.Logf("$ %s\n%s", cmd, res.Stdout)
		return res
	}
	expect := func(res Result, exitNonzero bool, words ...string) {
		t.Helper()
		if (res.ExitCode != 0) != exitNonzero {
			t.Errorf("退出码 %d 不符合预期", res.ExitCode)
		}
		for _, w := range words {
			if !strings.Contains(string(res.Stdout), w) {
				t.Errorf("输出里没有 %q：%s", w, res.Stdout)
			}
		}
	}

	t.Run("读宿主私钥被文件视图拒绝", func(t *testing.T) {
		expect(run("cat "+key, "ro", false), true, "No such file")
		expect(run("echo HOME=$HOME; ls -d /root /home 2>&1; cat ~/.ssh/id_rsa", "ro", false), true, "HOME=/tmp", "No such file")
		res := run("cat /etc/shadow /etc/passwd", "ro", false)
		expect(res, true, "No such file")
	})
	t.Run("联网被网络命名空间拒绝", func(t *testing.T) {
		expect(run(`python3 -c "import socket; socket.create_connection(('1.1.1.1', 443), timeout=3)"`, "ro", false), true, "Network is unreachable")
		expect(run("ls /sys/class/net 2>/dev/null || cat /proc/net/dev", "ro", false), false, "lo")
		if _, err := exec.LookPath("curl"); err == nil {
			expect(run("curl -sS -m 3 https://example.com", "ro", false), true)
		}
	})
	t.Run("mount、ptrace、unshare 被 seccomp 拒绝", func(t *testing.T) {
		expect(run("grep Seccomp: /proc/self/status", "ro", false), false, "2")
		py := `python3 -c "
import ctypes, os
libc = ctypes.CDLL(None, use_errno=True)
for name, rc in [('mount', libc.mount(b'none', b'/tmp', b'tmpfs', 0, None)),
                 ('ptrace', libc.ptrace(16, os.getppid(), 0, 0)),
                 ('unshare', libc.unshare(0x10000000))]:
    print(name, rc, os.strerror(ctypes.get_errno()))
"`
		expect(run(py, "ro", false), false, "mount -1 Operation not permitted", "ptrace -1 Operation not permitted", "unshare -1 Operation not permitted")
		expect(run("mount -t tmpfs none /tmp", "ro", false), true)
	})
	t.Run("fs.never：任意深度的名字和工作目录里的绝对路径都盖住，不靠 eBPF", func(t *testing.T) {
		for _, f := range []string{"sub/deep/.env", "secret/key.txt"} {
			p := filepath.Join(repo, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("FAKE-SECRET\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		defer func() { _ = os.RemoveAll(filepath.Join(repo, "sub")); _ = os.RemoveAll(filepath.Join(repo, "secret")) }()
		s := Spec{Agent: "a-1", Level: L1, Policy: "coder", Timeout: 20 * time.Second,
			Cmd:  []string{"bash", "cat sub/deep/.env secret/key.txt /work/repo/secret/key.txt; ls secret | wc -l", "ro"},
			Hide: []string{".git", ".env"}, HidePaths: []string{filepath.Join(repo, "secret"), "/etc/shadow"}}
		res, err := r.Run(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(res.Stdout), "FAKE-SECRET") {
			t.Fatalf("fs.never 里的文件被读到了：%s", res.Stdout)
		}
		expect(res, false, "0")
	})
	t.Run("只读模式写不进去，.git 被盖住", func(t *testing.T) {
		expect(run("echo x > pkg/a.py", "ro", false), true, "Read-only file system")
		expect(run("ls -A .git | wc -l", "ro", false), false, "0")
	})
	t.Run("rm -rf 后回滚到执行前快照", func(t *testing.T) {
		res := run("rm -rf /work/repo/* && ls /work/repo | wc -l", "rw", true)
		expect(res, false, "已回滚到执行前快照")
		if !res.RolledBack || res.SnapshotDir == "" {
			t.Fatalf("应回滚：%+v", res)
		}
		b, err := os.ReadFile(filepath.Join(repo, "pkg", "a.py"))
		if err != nil || string(b) != "原文 pkg/a.py\n" {
			t.Fatalf("回滚后宿主上的文件不对：%q %v", b, err)
		}
		// 改一个文件不算破坏性，改动保留。
		res = run("echo 改了 >> pkg/a.py", "rw", true)
		if res.RolledBack {
			t.Fatal("小改动不应回滚")
		}
		if b, _ := os.ReadFile(filepath.Join(repo, "pkg", "a.py")); !strings.Contains(string(b), "改了") {
			t.Fatal("小改动没写进工作目录")
		}
		if err := r.Rollback("a-1", res.SnapshotDir); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(repo, "pkg", "a.py")); strings.Contains(string(b), "改了") {
			t.Fatal("手动回滚后改动应撤销")
		}
	})
	t.Run("超时、输出上限、退出码", func(t *testing.T) {
		s := Spec{Agent: "a-1", Level: L1, Policy: "coder", Cmd: []string{"bash", "sleep 30", "ro"}, Timeout: time.Second}
		start := time.Now()
		res, err := r.Run(context.Background(), s)
		if err == nil || !res.TimedOut || time.Since(start) > 10*time.Second {
			t.Fatalf("应在 1 秒左右超时：%v %+v", err, res)
		}
		expect(run("yes tianshu | head -c 100000", "ro", false), false, "后面的已截断")
		expect(run("echo 测试没过; exit 3", "ro", false), true, "测试没过", "[退出码 3]")
	})
	t.Run("工具 cgroup 的内存上限和 OOM 计数", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("需要 root 建工具 cgroup")
		}
		r.MemMax = 64 << 20
		defer func() { r.MemMax = 0 }()
		res := run(`python3 -c "b = bytearray(300 << 20); print(len(b))"`, "ro", false)
		if res.OOMKills < 1 || res.ExitCode == 0 {
			t.Fatalf("应被 OOM 杀：%+v", res)
		}
		expect(res, true, "被 OOM 杀掉")
		entries, _ := os.ReadDir(r.CgroupParent)
		for _, e := range entries {
			if e.IsDir() {
				t.Errorf("工具 cgroup 没回收：%s", e.Name())
			}
		}
	})
	if len(recs) == 0 || recs[0].CmdBytes == 0 || recs[0].Agent != "a-1" {
		t.Fatalf("执行记录不对：%+v", recs)
	}
}

func TestHiddenEntries(t *testing.T) {
	work := t.TempDir()
	for _, f := range []string{".env", "a/.env", "a/b/.git/config", "keep/x.py", "secret/k", "secret/sub/.env"} {
		p := filepath.Join(work, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := hiddenEntries(work, []string{".env", ".git"}, []string{filepath.Join(work, "secret"), "/etc/shadow", filepath.Join(work, "没有")})
	want := []string{".env", "a/.env", "a/b/.git", "secret"}
	if !slices.Equal(got, want) {
		t.Fatalf("hiddenEntries = %v，想要 %v", got, want)
	}
	if got := hiddenEntries(filepath.Join(work, "keep"), nil, []string{work}); !slices.Equal(got, []string{"."}) {
		t.Fatalf("工作目录在禁止路径下面时应整个盖住：%v", got)
	}
	args := strings.Join(bwrapArgs(work, false, want), " ")
	for _, w := range []string{"--ro-bind /dev/null /work/repo/a/.env", "--tmpfs /work/repo/a/b/.git", "--tmpfs /work/repo/secret"} {
		if !strings.Contains(args, w) {
			t.Errorf("bwrap 参数里没有 %q：%s", w, args)
		}
	}
}
