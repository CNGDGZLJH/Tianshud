package sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tianshu/guest/protocol"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
)

const guestInput = "来自 guest 只读盘的输入\x00\xff\n"

func firecrackerFixture(t *testing.T) (bin, dir string) {
	t.Helper()
	bin, kernel := os.Getenv("TIANSHU_TEST_FIRECRACKER"), os.Getenv("TIANSHU_TEST_KERNEL")
	if bin == "" && kernel == "" {
		t.Skip("设置 TIANSHU_TEST_FIRECRACKER 和 TIANSHU_TEST_KERNEL 以运行真实 microVM")
	}
	if !filepath.IsAbs(bin) || !filepath.IsAbs(kernel) {
		t.Fatal("测试需要 Firecracker 和 guest 内核的绝对路径")
	}
	dir = t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(filepath.Join(root, "dev"), 0700); err != nil {
		t.Fatal(err)
	}
	inputDir := filepath.Join(root, "work", "repo", "src")
	if err := os.MkdirAll(inputDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inputDir, "demo"), []byte(guestInput), 0400); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(root, "init"), "./testdata/bootprobe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 guest: %v\n%s", err, out)
	}
	agent := exec.Command("go", "build", "-trimpath", "-ldflags", "-X tianshu/internal/version.Version=vsock-test-build", "-o", filepath.Join(root, "tsagent"), "../../guest/tsagent")
	agent.Env = build.Env
	if out, err := agent.CombinedOutput(); err != nil {
		t.Fatalf("构建 tsagent: %v\n%s", err, out)
	}
	disk := filepath.Join(dir, "root.ext4")
	if out, err := exec.Command("mke2fs", "-q", "-t", "ext4", "-d", root, disk, "16M").CombinedOutput(); err != nil {
		t.Fatalf("创建测试盘: %v\n%s", err, out)
	}
	config := map[string]any{
		"boot-source":    map[string]any{"kernel_image_path": kernel, "boot_args": "console=ttyS0 reboot=k panic=1 pci=off root=/dev/vda ro init=/init"},
		"drives":         []map[string]any{{"drive_id": "root", "path_on_host": disk, "is_root_device": true, "is_read_only": true}},
		"machine-config": map[string]int{"vcpu_count": 1, "mem_size_mib": 128},
		"vsock":          map[string]any{"guest_cid": 3, "uds_path": "guest.sock"},
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "boot.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func launchTestVM(t *testing.T, bin, dir, name string, args ...string) (string, func()) {
	t.Helper()
	log := filepath.Join(dir, name+".log")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	cmd := exec.CommandContext(ctx, bin, append([]string{"--api-sock", name + ".sock"}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, f, f
	err = cmd.Start()
	closeErr := f.Close()
	if err != nil {
		cancel()
		t.Fatalf("启动 VMM: %v", errors.Join(err, closeErr))
	}
	stop := sync.OnceFunc(func() {
		cancel()
		if err := cmd.Wait(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != -1 {
				t.Errorf("VMM 退出: %v", err)
			}
		}
	})
	t.Cleanup(stop)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	return log, stop
}

func waitHeartbeat(t *testing.T, log string, after int) (string, int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == "TIANSHU_GUEST" {
				if n, err := strconv.Atoi(fields[2]); err == nil && n > after {
					return fields[1], n
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 guest 串口超时：\n%s", data)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func requireGuestVersion(t *testing.T, socket, log string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		v, err := sandbox.GuestVersion(ctx, socket)
		if err == nil {
			if v != "vsock-test-build" {
				t.Fatalf("tsagent 构建版本 %q", v)
			}
			t.Logf("从 %s 读到 tsagent 版本 %s", filepath.Base(socket), v)
			return
		}
		if ctx.Err() != nil {
			data, readErr := os.ReadFile(log)
			t.Fatalf("tsagent 握手: %v，串口日志 (%v):\n%s", err, readErr, data)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func guestReader(t *testing.T, socket string, snapshots *sandbox.GuestSnapshots) *policy.Executor {
	t.Helper()
	dir := t.TempDir()
	runner := sandbox.GuestReadFileRunner{Sockets: map[string]string{"agent-1": socket}}
	role := "role: reader\nsandbox:\n  default: 3\nfs:\n  ro: [/work/repo/src]\ntools:\n  allow: [read_file]\n"
	if snapshots != nil {
		role += "  snapshot_before: [read_file]\n"
		runner.Snapshots = map[string]*sandbox.GuestSnapshots{socket: snapshots}
	}
	if err := os.WriteFile(filepath.Join(dir, "reader.yaml"), []byte(role), 0600); err != nil {
		t.Fatal(err)
	}
	policies, err := policy.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &policy.Executor{
		Policies: policies,
		Tools:    map[string]policy.ToolBuilder{"read_file": policy.BuildReadFile},
		Runners:  []sandbox.Runner{runner},
	}
}

func requireGuestReadFile(t *testing.T, socket string) {
	t.Helper()
	e := guestReader(t, socket, nil)
	read := func(agent, path string) (sandbox.Result, error) {
		return e.RunTool(context.Background(), agent, "reader", "read_file", map[string]any{"path": path})
	}
	if res, err := read("agent-1", "src/missing"); !errors.Is(err, protocol.ErrReadFile) || len(res.Stdout) != 0 {
		t.Fatalf("guest 中缺失的文件：%+v, %v", res, err)
	}
	if res, err := read("agent-2", "src/demo"); err == nil || len(res.Stdout) != 0 {
		t.Fatalf("未分配 VM 的 Agent 读取文件：%+v, %v", res, err)
	}
	if _, err := read("agent-1", "private/demo"); !errors.Is(err, policy.ErrToolDenied) {
		t.Fatalf("角色权限未生效：%v", err)
	}
	res, err := read("agent-1", "src/demo")
	if err != nil || res.ExitCode != 0 || res.TimedOut || string(res.Stdout) != guestInput || res.SnapshotDir != "" {
		t.Fatalf("读取只读盘：%+v, %v", res, err)
	}
	t.Logf("%s 从 guest 只读盘原样读回 %d 字节", filepath.Base(socket), len(res.Stdout))
}

func TestFirecrackerColdBoot(t *testing.T) {
	bin, dir := firecrackerFixture(t)
	log, _ := launchTestVM(t, bin, dir, "cold", "--config-file", "boot.json")
	boot, n := waitHeartbeat(t, log, 0)
	t.Logf("guest 已启动：%s，计数 %d", boot, n)
	requireGuestVersion(t, filepath.Join(dir, "guest.sock"), log)
	requireGuestReadFile(t, filepath.Join(dir, "guest.sock"))
}

func TestFirecrackerSnapshotRoundTrip(t *testing.T) {
	bin, dir := firecrackerFixture(t)
	log, stop := launchTestVM(t, bin, dir, "source", "--config-file", "boot.json")
	boot, before := waitHeartbeat(t, log, 1)
	socket := filepath.Join(dir, "guest.sock")
	requireGuestVersion(t, socket, log)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	api := sandbox.FirecrackerAPI{Socket: filepath.Join(dir, "source.sock")}
	broken := guestReader(t, socket, &sandbox.GuestSnapshots{API: api, Directory: filepath.Join(dir, "missing")})
	args := map[string]any{"path": "src/demo"}
	if res, err := broken.RunTool(ctx, "agent-1", "reader", "read_file", args); !errors.Is(err, os.ErrNotExist) || res.SnapshotDir != "" || len(res.Stdout) != 0 {
		t.Fatalf("无法保存快照时应拒绝读取：%+v, %v", res, err)
	}
	requireGuestVersion(t, socket, log)
	reader := guestReader(t, socket, &sandbox.GuestSnapshots{API: api, Directory: dir})
	res, err := reader.RunTool(ctx, "agent-1", "reader", "read_file", args)
	if err != nil || res.TimedOut || res.ExitCode != 0 || string(res.Stdout) != guestInput || filepath.Dir(res.SnapshotDir) != dir {
		t.Fatalf("带执行前快照的读取：%+v, %v", res, err)
	}
	t.Logf("策略触发执行前快照，源 VM 读回 %d 字节", len(res.Stdout))
	waitHeartbeat(t, log, before)
	stop()

	restoredLog, _ := launchTestVM(t, bin, dir, "target")
	target := sandbox.FirecrackerAPI{Socket: filepath.Join(dir, "target.sock")}
	for {
		c, err := net.DialTimeout("unix", target.Socket, 100*time.Millisecond)
		if err == nil {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("等待新 VMM 的套接字: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	targetVSock := filepath.Join(dir, "restored.sock")
	if err := target.RestoreWithVSock(ctx, res.SnapshotDir, targetVSock); err != nil {
		t.Fatal(err)
	}
	resumedBoot, after := waitHeartbeat(t, restoredLog, before)
	if resumedBoot != boot {
		t.Fatalf("恢复后 guest 启动标识变化：%s -> %s", boot, resumedBoot)
	}
	requireGuestVersion(t, targetVSock, restoredLog)
	requireGuestReadFile(t, targetVSock)
	t.Logf("同一 guest %s 在新 VMM 中继续计数：%d -> %d", boot, before, after)
}
