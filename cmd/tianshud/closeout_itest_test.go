//go:build linux && itest

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tianshu/internal/acb"
	"tianshu/internal/bus"
	"tianshu/internal/cgroup"
	"tianshu/internal/lifecycle"
	"tianshu/internal/sched"
	"tianshu/internal/store"
)

func acceptanceRuntime(t *testing.T) (*cgroup.Manager, *lifecycle.Manager) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root 创建专用 cgroup")
	}
	root, err := os.MkdirTemp("/sys/fs/cgroup", "tianshu-closeout-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(root); err != nil {
			t.Error(err)
		}
	})
	cg := &cgroup.Manager{Root: root}
	if err := cg.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	lc := lifecycle.NewManager(st, cg)
	t.Cleanup(func() {
		for _, a := range lc.List() {
			if err := cg.Remove(a.ID); err != nil {
				t.Error(err)
			}
		}
	})
	return cg, lc
}

func runAcceptanceTasks(t *testing.T, capacity sched.Resources, fifo bool, want []sched.Task) (time.Duration, int) {
	t.Helper()
	_, lc := acceptanceRuntime(t)
	type outcome struct {
		id      string
		elapsed time.Duration
		peak    int64
	}
	results := make(chan outcome, len(want))
	sc := sched.New(capacity, nil)
	if fifo {
		sc.UseFIFO()
	}
	start := taskStarter(lc, sc.SetAgent, func(id string, d time.Duration, peak int64) { results <- outcome{id, d, peak} }, func(id string) { results <- outcome{id, 0, 0} })
	for i := range want {
		if err := sc.Submit(&want[i]); err != nil {
			t.Fatal(err)
		}
	}
	begin := time.Now()
	peakRunning, running, done := 0, 0, 0
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for done < len(want) {
		select {
		case <-ticker.C:
			for _, id := range sc.Admit() {
				task, err := sc.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				running++
				peakRunning = max(peakRunning, running)
				start(task)
			}
		case result := <-results:
			if result.elapsed <= 0 {
				t.Fatalf("任务 %s 未完成", result.id)
			}
			if err := sc.Complete(result.id, result.elapsed, result.peak); err != nil {
				t.Fatal(err)
			}
			done++
			running--
		case <-deadline.C:
			t.Fatalf("验收超时，完成 %d/%d", done, len(want))
		}
	}
	return time.Since(begin), peakRunning
}

func TestCloseoutFigure42(t *testing.T) {
	makeTasks := func() []sched.Task {
		return []sched.Task{
			{ID: "P", Est: 1}, {ID: "D", Est: 2, Deps: []string{"P"}},
			{ID: "C2", Est: 1, Deps: []string{"P"}}, {ID: "C1", Est: 4, Deps: []string{"P"}},
			{ID: "T2", Est: 1, Deps: []string{"C2"}}, {ID: "T1", Est: 2, Deps: []string{"C1"}},
		}
	}
	tasks := func() []sched.Task {
		jobs := makeTasks()
		for i := range jobs {
			jobs[i].Demand.CPU = 1
			jobs[i].Role = "demo"
		}
		return jobs
	}
	fifo, _ := runAcceptanceTasks(t, sched.Resources{CPU: 2}, true, tasks())
	critical, _ := runAcceptanceTasks(t, sched.Resources{CPU: 2}, false, tasks())
	t.Logf("FIFO=%v，关键路径=%v", fifo, critical)
	if critical >= fifo {
		t.Fatal("关键路径耗时未低于 FIFO")
	}
}

func TestCloseoutMemoryAdmission(t *testing.T) {
	jobs := make([]sched.Task, 20)
	for i := range jobs {
		jobs[i] = sched.Task{ID: fmt.Sprintf("job-%02d", i), Role: "demo", Est: 1, Demand: sched.Resources{Mem: 2 << 30}}
	}
	elapsed, peak := runAcceptanceTasks(t, sched.Resources{Mem: 8 << 30}, false, jobs)
	t.Logf("20 个任务完成，最大同时运行 %d，耗时 %v", peak, elapsed)
	if peak != 4 {
		t.Fatalf("最大并发=%d，期望 4", peak)
	}
}

func TestCloseoutMailboxFanout(t *testing.T) {
	cg, lc := acceptanceRuntime(t)
	mailbox, err := bus.NewMemBus(bus.WithRecvWait(lc.BeginRecvWait))
	if err != nil {
		t.Fatal(err)
	}
	spawn := func(role string) *acb.ACB {
		t.Helper()
		a, err := lc.Spawn(lifecycle.SpawnRequest{Role: role, Cmd: []string{"sleep", "30"}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	planner := spawn("planner").ID
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		child := spawn("coder")
		coder := child.ID
		// 等待 sleep 完成启动并进入休眠，再打开 CPU 计量窗口。
		statPath := fmt.Sprintf("/proc/%d/stat", child.PID)
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			raw, err := os.ReadFile(statPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := strings.CutPrefix(string(raw), fmt.Sprintf("%d (sleep) S ", child.PID)); ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s 未进入 sleep 休眠状态: %s", coder, raw)
			}
		}
		result := make(chan error, 1)
		go func() {
			msg, err := mailbox.Recv(ctx, coder)
			if err == nil && msg.From != planner {
				err = fmt.Errorf("发送方错误: %s", msg.From)
			}
			if err == nil {
				err = mailbox.Send(ctx, bus.Message{From: coder, To: planner, ReplyTo: msg.ID})
			}
			result <- err
		}()
		waiting := acb.Waiting
		if _, err := lc.Wait(coder, &waiting, 2*time.Second); err != nil {
			t.Fatal(err)
		}
		before, err := cg.Stats(coder)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		after, err := cg.Stats(coder)
		if err != nil {
			t.Fatal(err)
		}
		if before.CPUUsec != after.CPUUsec {
			t.Fatalf("%s 等待期间 CPU 增量=%d µs", coder, after.CPUUsec-before.CPUUsec)
		}
		request := bus.Message{ID: fmt.Sprintf("request-%d", i), From: planner, To: coder}
		if err := mailbox.Send(ctx, request); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		reply, err := mailbox.Recv(ctx, planner)
		if err != nil || reply.From != coder || reply.ReplyTo != request.ID {
			t.Fatalf("回复=%+v，错误=%v", reply, err)
		}
		t.Logf("%s WAITING 期间 CPU 增量=0 µs，Planner 收到回复", coder)
	}
}

func TestCloseoutRealPSI(t *testing.T) {
	cg, lc := acceptanceRuntime(t)
	stress, err := exec.LookPath("stress-ng")
	if err != nil {
		t.Skip("需要 stress-ng")
	}
	if err := os.WriteFile(filepath.Join(cg.Root, "memory.max"), []byte("268435456"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg.Root, "memory.high"), []byte("33554432"), 0o644); err != nil {
		t.Fatal(err)
	}
	victim, err := lc.Spawn(lifecycle.SpawnRequest{Role: "demo", Cmd: []string{"sleep", "100"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cg.Create("pressure"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cg.Remove("pressure"); err != nil {
			t.Error(err)
		}
	})
	fd, err := cg.FD("pressure")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	cmd := exec.Command(stress, "--vm", "1", "--vm-bytes", "128M", "--vm-keep", "--timeout", "45s")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(fd.Fd())}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	gate := sched.NewPressureGate()
	probe := sched.New(sched.Resources{CPU: 1}, nil)
	probe.SetAdmitGate(gate.AdmitAllowed)
	if err := probe.Submit(&sched.Task{ID: "psi-probe", Demand: sched.Resources{CPU: 1}}); err != nil {
		t.Fatal(err)
	}
	fb := feedback{list: lc.List, suspend: lc.Suspend, resume: lc.Resume, enforcer: sched.NewCgroupEnforcer(), gate: gate, pressurePath: filepath.Join(cg.Root, "memory.pressure")}
	peak := 0.0
	for deadline := time.Now().Add(35 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		fb.step()
		p, err := sched.ReadPressure(fb.pressurePath)
		if err != nil {
			t.Fatal(err)
		}
		peak = max(peak, p.SomeAvg10)
		a, err := lc.Get(victim.ID)
		if err != nil {
			t.Fatal(err)
		}
		if a.State == acb.Suspended && !gate.AdmitAllowed() {
			break
		}
	}
	a, err := lc.Get(victim.ID)
	if err != nil || a.State != acb.Suspended || gate.AdmitAllowed() {
		t.Fatalf("未观测到暂停准入及挂起，PSI 峰值 %.2f%%，Agent=%+v，错误=%v", peak, a, err)
	}
	if started := probe.Admit(); len(started) != 0 {
		t.Fatalf("内存压力下仍准入任务: %v", started)
	}
	if err := cg.Kill("pressure"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		fb.step()
		a, err = lc.Get(victim.ID)
		if err != nil {
			t.Fatal(err)
		}
		if a.State == acb.Ready && gate.AdmitAllowed() {
			if started := probe.Admit(); len(started) != 1 || started[0] != "psi-probe" {
				t.Fatalf("压力下降后未恢复准入: %v", started)
			}
			t.Logf("PSI 峰值 %.2f%%，暂停准入、挂起与恢复均已观测", peak)
			return
		}
	}
	t.Fatal("压力下降后未恢复")
}

// TestCloseoutCPUCompetition 在同一 CPU 上比较默认调度器和天枢策略。
func TestCloseoutCPUCompetition(t *testing.T) {
	// 先判前提再起运行时：没设加载器、内核没有 sched_ext（如 openEuler 24.03 原版 6.6 内核）时跳过
	if os.Getenv("TIANSHU_SCX_LOADER") == "" {
		t.Skip("需要设置 TIANSHU_SCX_LOADER 为加载器绝对路径")
	}
	if _, err := os.Stat("/sys/kernel/sched_ext/state"); err != nil {
		t.Skip("内核没有 sched_ext")
	}
	_, lc := acceptanceRuntime(t)
	state := func() string {
		t.Helper()
		raw, err := os.ReadFile("/sys/kernel/sched_ext/state")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	if state() != "disabled" {
		t.Fatal("请先卸载当前 sched_ext 策略")
	}
	loader := os.Getenv("TIANSHU_SCX_LOADER")
	if loader == "" {
		t.Skip("需要设置 TIANSHU_SCX_LOADER 为加载器绝对路径")
	}
	var affinity unix.CPUSet
	if err := unix.SchedGetaffinity(0, &affinity); err != nil {
		t.Fatal(err)
	}
	cpu := 0
	for cpu < 1024 && !affinity.IsSet(cpu) {
		cpu++
	}
	if cpu == 1024 {
		t.Fatal("当前进程没有可用 CPU")
	}
	measure := func(ext bool) time.Duration {
		t.Helper()
		barrier := filepath.Join(t.TempDir(), "start")
		var jobs []*acb.ACB
		defer func() {
			exited := acb.Exited
			for _, a := range jobs {
				if err := lc.Kill(a.ID, "killed"); err != nil {
					t.Error(err)
					continue
				}
				if _, err := lc.Wait(a.ID, &exited, 3*time.Second); err != nil {
					t.Errorf("等待上一轮进程退出 %s: %v", a.ID, err)
				}
			}
		}()
		for i := 0; i <= 10; i++ {
			class, budget := sched.Background, "5"
			if i == 0 {
				class, budget = sched.Critical, "0.4"
			}
			a, err := lc.Spawn(lifecycle.SpawnRequest{Role: "demo", Quota: acb.Quota{CPUWeight: 100}, Cmd: []string{
				"taskset", "-c", fmt.Sprint(cpu), "python3", "-c", `import pathlib,sys,time
ready=pathlib.Path(sys.argv[1]); ready.touch()
while not pathlib.Path(sys.argv[2]).exists(): time.sleep(.01)
target=time.process_time()+float(sys.argv[3])
while time.process_time()<target: pass`, barrier + fmt.Sprint(i), barrier, budget}})
			if err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, a)
			if ext {
				if err := sched.NewScxEnforcer().SetClass(a.CgroupPath, class); err != nil {
					t.Fatal(err)
				}
			}
		}
		for i := range jobs {
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, err := os.Stat(barrier + fmt.Sprint(i))
				if err == nil {
					break
				}
				if !os.IsNotExist(err) || time.Now().After(deadline) {
					t.Fatalf("任务 %d 未就绪: %v", i, err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		start := time.Now()
		if err := os.WriteFile(barrier, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		exited := acb.Exited
		a, err := lc.Wait(jobs[0].ID, &exited, 15*time.Second)
		if err != nil || a.ExitReason != "done" {
			t.Fatalf("关键任务未完成: %+v %v", a, err)
		}
		if ext && state() != "enabled" {
			t.Fatal("测量期间 sched_ext 已卸载")
		}
		return time.Since(start)
	}
	baseline := measure(false)
	cmd := exec.Command(loader)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Signal(os.Interrupt)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); state() != "enabled"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("加载器未启用策略")
		}
	}
	ops, err := os.ReadFile("/sys/kernel/sched_ext/root/ops")
	if err != nil || strings.TrimSpace(string(ops)) != "tianshu" {
		t.Fatalf("ops=%q，错误=%v", ops, err)
	}
	candidate := measure(true)
	t.Logf("单 CPU 上 1 个关键任务与 10 个后台任务竞争，默认=%v，sched_ext=%v", baseline, candidate)
	if candidate >= baseline {
		t.Fatal("本次 sched_ext 未缩短关键任务完成时间")
	}
}

// TestCloseoutCPUWeight 是路线三的真机对照（第 4 章验收标准最后一条）：和 TestCloseoutCPUCompetition
// 同样的负载——单个 CPU 上 1 个关键任务（0.4 秒 CPU）和 10 个后台任务（各 5 秒）竞争——只是类别用
// CgroupEnforcer 写成 cpu.weight（关键 800、后台 10），对照组全部保持 100。不需要 sched_ext。
func TestCloseoutCPUWeight(t *testing.T) {
	_, lc := acceptanceRuntime(t)
	var affinity unix.CPUSet
	if err := unix.SchedGetaffinity(0, &affinity); err != nil {
		t.Fatal(err)
	}
	cpu := 0
	for cpu < 1024 && !affinity.IsSet(cpu) {
		cpu++
	}
	if cpu == 1024 {
		t.Fatal("当前进程没有可用 CPU")
	}
	measure := func(weighted bool) time.Duration {
		t.Helper()
		barrier := filepath.Join(t.TempDir(), "start")
		var jobs []*acb.ACB
		defer func() {
			exited := acb.Exited
			for _, a := range jobs {
				_ = lc.Kill(a.ID, "killed")
				_, _ = lc.Wait(a.ID, &exited, 3*time.Second)
			}
		}()
		for i := 0; i <= 10; i++ {
			class, budget := sched.Background, "5"
			if i == 0 {
				class, budget = sched.Critical, "0.4"
			}
			a, err := lc.Spawn(lifecycle.SpawnRequest{Role: "demo", Quota: acb.Quota{CPUWeight: 100}, Cmd: []string{
				"taskset", "-c", fmt.Sprint(cpu), "python3", "-c", `import pathlib,sys,time
ready=pathlib.Path(sys.argv[1]); ready.touch()
while not pathlib.Path(sys.argv[2]).exists(): time.sleep(.01)
target=time.process_time()+float(sys.argv[3])
while time.process_time()<target: pass`, barrier + fmt.Sprint(i), barrier, budget}})
			if err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, a)
			if weighted {
				if err := sched.NewCgroupEnforcer().SetClass(a.CgroupPath, class); err != nil {
					t.Fatal(err)
				}
			}
		}
		for i := range jobs {
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(barrier + fmt.Sprint(i)); err == nil {
					break
				} else if !os.IsNotExist(err) || time.Now().After(deadline) {
					t.Fatalf("任务 %d 未就绪: %v", i, err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		start := time.Now()
		if err := os.WriteFile(barrier, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		exited := acb.Exited
		a, err := lc.Wait(jobs[0].ID, &exited, 15*time.Second)
		if err != nil || a.ExitReason != "done" {
			t.Fatalf("关键任务未完成: %+v %v", a, err)
		}
		return time.Since(start)
	}
	var base, weighted []time.Duration
	for range 3 {
		base, weighted = append(base, measure(false)), append(weighted, measure(true))
	}
	slices.Sort(base)
	slices.Sort(weighted)
	t.Logf("路线三：单 CPU 上 1 个关键任务与 10 个后台任务竞争，三轮中位数 不设权重=%v，cpu.weight 800/10=%v（各轮 %v / %v）",
		base[1], weighted[1], base, weighted)
	if weighted[1] >= base[1] {
		t.Fatal("cpu.weight 没有缩短关键任务完成时间")
	}
}
