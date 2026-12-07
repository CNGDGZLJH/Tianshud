package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tianshu/guest/protocol"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
)

// 第 5 章 L3 的实机验收（快照池、tsagent exec/put/get、回滚）。需要 KVM 和 make rootfs 做的根盘：
//
//	TIANSHU_TEST_FIRECRACKER=… TIANSHU_TEST_KERNEL=… TIANSHU_TEST_ROOTFS=… go test -run ^TestVMPool ./internal/sandbox
//
// 设了 TIANSHU_BENCH_OUT 时，把 L3 冷启动、快照恢复的延迟和内存写成 E3 的 CSV（表 9.1）。
func poolFixture(t *testing.T) *sandbox.VMPool {
	t.Helper()
	bin, kernel, rootfs := os.Getenv("TIANSHU_TEST_FIRECRACKER"), os.Getenv("TIANSHU_TEST_KERNEL"), os.Getenv("TIANSHU_TEST_ROOTFS")
	if bin == "" || kernel == "" || rootfs == "" {
		t.Skip("设置 TIANSHU_TEST_FIRECRACKER、TIANSHU_TEST_KERNEL、TIANSHU_TEST_ROOTFS 以运行真实的快照池")
	}
	return &sandbox.VMPool{Firecracker: bin, Kernel: kernel, RootFS: rootfs, Dir: t.TempDir(), Size: 4}
}

// rssMB 读 Firecracker 进程的常驻内存（含 guest 已经碰过的内存页）。
func rssMB(t *testing.T, vm *sandbox.VM) float64 {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", vm.PID()))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 64)
			if err != nil {
				t.Fatal(err)
			}
			return kb / 1024
		}
	}
	t.Fatal("没有 VmRSS")
	return 0
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

const calc = "def add(a, b):\n    return a + b\n"
const calcTest = "from calc import add\n\n\ndef test_add():\n    assert add(2, 3) == 5\n"

func putRepo(t *testing.T, ctx context.Context, vm *sandbox.VM) {
	t.Helper()
	for name, body := range map[string]string{"calc.py": calc, "test_calc.py": calcTest} {
		if err := sandbox.GuestPut(ctx, vm.VSock, "/work/repo/"+name, []byte(body), 0); err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
	}
}

func pytest(t *testing.T, ctx context.Context, vm *sandbox.VM) protocol.ExecResult {
	t.Helper()
	r, err := sandbox.GuestExec(ctx, vm.VSock, protocol.ExecRequest{
		Cmd: []string{"python3", "-m", "pytest", "-q", "-p", "no:cacheprovider"}, Dir: "/work/repo", TimeoutMS: 60000,
	})
	if err != nil {
		t.Fatalf("pytest: %v", err)
	}
	return r
}

func TestVMPoolL3(t *testing.T) {
	p := poolFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// 1. 冷启动：从起 Firecracker 到 tsagent 应答 ping
	var coldMS, coldMB []float64
	for range 5 {
		vm, err := p.ColdBoot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		coldMS, coldMB = append(coldMS, float64(vm.Ready.Microseconds())/1000), append(coldMB, rssMB(t, vm))
		if err := p.Release(vm); err != nil {
			t.Fatal(err)
		}
	}
	// 2. 金快照，后台补池
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	// 3. 从快照恢复
	var restMS, restMB []float64
	for range 5 {
		vm, err := p.Restore(ctx, p.Golden())
		if err != nil {
			t.Fatal(err)
		}
		restMS, restMB = append(restMS, float64(vm.Ready.Microseconds())/1000), append(restMB, rssMB(t, vm))
		if err := p.Release(vm); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("L3 冷启动：中位 %.1f ms，RSS %.1f MB（%v）", median(coldMS), median(coldMB), coldMS)
	t.Logf("L3 快照恢复：中位 %.1f ms，RSS %.1f MB（%v）", median(restMS), median(restMB), restMS)
	if median(restMS) >= median(coldMS) {
		t.Errorf("快照恢复（%.1f ms）不比冷启动（%.1f ms）快", median(restMS), median(coldMS))
	}

	// 4. 连续请求 20 个 L3 沙箱：没有一个现场冷启动
	for deadline := time.Now().Add(30 * time.Second); p.Idle() < p.Size && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	cold0, hit0, miss0 := p.ColdBoots.Load(), p.Hits.Load(), p.Misses.Load()
	var vms []*sandbox.VM
	var acqMS []float64
	for range 20 {
		start := time.Now()
		vm, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		acqMS = append(acqMS, float64(time.Since(start).Microseconds())/1000)
		if err := sandbox.GuestPing(ctx, vm.VSock); err != nil {
			t.Fatal(err)
		}
		vms = append(vms, vm)
	}
	for _, vm := range vms {
		if err := p.Release(vm); err != nil {
			t.Fatal(err)
		}
	}
	if d := p.ColdBoots.Load() - cold0; d != 0 {
		t.Errorf("连续 20 次 Acquire 里冷启动了 %d 次", d)
	}
	t.Logf("连续 20 次 Acquire：池命中 %d 次、池空现场从快照恢复 %d 次、冷启动 0 次；每次用时 %v ms",
		p.Hits.Load()-hit0, p.Misses.Load()-miss0, acqMS)

	// 5. 在 microVM 里跑 pytest
	vm, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Release(vm) }()
	putRepo(t, ctx, vm)
	if r := pytest(t, ctx, vm); r.Exit != 0 || !strings.Contains(string(r.Stdout), "1 passed") {
		t.Fatalf("pytest：exit %d\n%s\n%s", r.Exit, r.Stdout, r.Stderr)
	} else {
		t.Logf("microVM 里 pytest 通过（%d ms）：%s", r.MS, strings.TrimSpace(string(r.Stdout)))
	}

	// 6. 经策略执行器：bash 执行前打快照，rm -rf / 以后回滚，VM 恢复可用
	dir := t.TempDir()
	role := "role: runner\nsandbox:\n  default: 3\ntools:\n  allow: [bash]\n  snapshot_before: [bash]\n"
	if err := os.WriteFile(filepath.Join(dir, "runner.yaml"), []byte(role), 0o600); err != nil {
		t.Fatal(err)
	}
	policies, err := policy.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &policy.Executor{
		Policies: policies,
		Tools: map[string]policy.ToolBuilder{"bash": func(_ *policy.Capability, args map[string]any) (sandbox.Spec, error) {
			cmd, ok := args["cmd"].(string)
			if !ok {
				return sandbox.Spec{}, policy.ErrToolArgs
			}
			return sandbox.Spec{Cmd: []string{"/bin/bash", "-c", cmd}}, nil
		}},
		Runners: []sandbox.Runner{sandbox.GuestExecRunner{
			Sockets: map[string]string{"agent-1": vm.VSock}, Snapshots: map[string]*sandbox.GuestSnapshots{vm.VSock: vm.Snap},
		}},
	}
	res, err := e.RunTool(ctx, "agent-1", "runner", "bash", map[string]any{"cmd": "rm -rf --no-preserve-root / 2>/dev/null; ls -A /work"})
	if err != nil || res.SnapshotDir == "" {
		t.Fatalf("rm -rf /：%+v %v", res, err)
	}
	t.Logf("rm -rf / 执行完（exit %d），/work 剩下：%q；执行前快照 %s", res.ExitCode, res.Stdout, filepath.Base(res.SnapshotDir))
	var ge *protocol.GuestError
	if _, err := sandbox.GuestGet(ctx, vm.VSock, "/work/repo/calc.py"); !errors.As(err, &ge) {
		t.Fatalf("rm -rf / 以后 calc.py 应当没了：%v", err)
	}
	start := time.Now()
	if err := p.Rollback(ctx, vm, res.SnapshotDir); err != nil {
		t.Fatal(err)
	}
	t.Logf("回滚到执行前快照用了 %.1f ms", float64(time.Since(start).Microseconds())/1000)
	if data, err := sandbox.GuestGet(ctx, vm.VSock, "/work/repo/calc.py"); err != nil || string(data) != calc {
		t.Fatalf("回滚后 calc.py：%q %v", data, err)
	}
	if r := pytest(t, ctx, vm); r.Exit != 0 {
		t.Fatalf("回滚后 pytest：exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}
	t.Log("回滚后文件回来了，pytest 照常通过")

	if out := os.Getenv("TIANSHU_BENCH_OUT"); out != "" {
		host, _ := os.Hostname()
		csv := "exp,config,start_latency_ms,mem_mb,n,status,host\n" +
			fmt.Sprintf("E3,L3-cold,%.1f,%.1f,%d,ok,%s\n", median(coldMS), median(coldMB), len(coldMS), host) +
			fmt.Sprintf("E3,L3-restore,%.1f,%.1f,%d,ok,%s\n", median(restMS), median(restMB), len(restMS), host)
		if err := os.WriteFile(out, []byte(csv), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("E3 的 L3 两行写到 %s", out)
	}
}
