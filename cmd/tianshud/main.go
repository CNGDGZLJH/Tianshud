// tianshud 是天枢的守护进程：在 Unix socket 上提供 HTTP 接口（规划书 1.3、2.5 节）。
//
// 负责人：刘金河。
// 用法：tianshud -config configs/dev.yaml
//
// 第 1 周组装 store → cgroup → lifecycle → supervisor → sched → api，
// 主循环每秒 RefreshAll + Admit；崩溃重启后 Recover 收养存量 Agent（M1 验收 5）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/api"
	"tianshu/internal/bus"
	"tianshu/internal/cgroup"
	"tianshu/internal/config"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/gateway"
	"tianshu/internal/lifecycle"
	"tianshu/internal/lifecycle/supervisor"
	"tianshu/internal/obs"
	"tianshu/internal/sched"
	"tianshu/internal/store"
	"tianshu/internal/version"
)

func main() {
	cfgPath := flag.String("config", "configs/dev.yaml", "配置文件")
	showVersion := flag.Bool("version", false, "打印版本后退出")
	var inputs []string
	flag.Func("tool-input", "给 Agent 分配只读输入，可重复：Agent:逻辑路径=宿主绝对路径", func(value string) error {
		inputs = append(inputs, value)
		return nil
	})
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	if err := run(*cfgPath, inputs); err != nil {
		slog.Error("tianshud 退出", "err", err)
		os.Exit(1)
	}
}

func run(cfgPath string, inputs []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runContext(ctx, cfgPath, inputs)
}

func runContext(parent context.Context, cfgPath string, inputs []string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("tianshud 需要 root（cgroup 写权限）")
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "/var/lib/tianshu"
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("建数据目录: %w", err)
	}

	st, err := store.Open(filepath.Join(cfg.DataDir, "tianshu.db"))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer func() { _ = st.Close() }()

	cgm := &cgroup.Manager{Root: "/sys/fs/cgroup/tianshu"}
	if exp := cfg.Experiment; exp != nil {
		if err := validateExperiment(exp); err != nil {
			return err
		}
		cgm.Root = filepath.Join("/sys/fs/cgroup", exp.Cgroup)
	}
	if err := cgm.Ensure(); err != nil {
		return fmt.Errorf("cgroup ensure: %w", err)
	}

	lc := lifecycle.NewManager(st, cgm)
	// Agent 通过这个 socket 回来调模型/工具/通信；显式注入，不靠环境变量继承。
	lc.SetSocket(cfg.Socket)
	if err := lc.EnableExitRecords(filepath.Join(cfg.DataDir, "exits")); err != nil {
		return err
	}
	_ = supervisor.New(lc, st, 3, time.Minute) // 钩子已接管 lc.OnFailed
	if cfg.HangTimeoutS > 0 {
		lc.SetHangTimeout(time.Duration(cfg.HangTimeoutS) * time.Second)
	}

	capR, err := admissionCapacity(cfg.Capacity)
	if err != nil {
		return err
	}
	if exp := cfg.Experiment; exp != nil && exp.MemoryMiB > 0 {
		limit := exp.MemoryMiB << 20
		if err := os.WriteFile(filepath.Join(cgm.Root, "memory.max"), []byte(fmt.Sprint(limit)), 0o644); err != nil {
			return fmt.Errorf("设置实验 cgroup 内存上限: %w", err)
		}
		if exp.Admission {
			capR.Mem = float64(limit)
		}
	}
	// sc 与 onStart 互相引用：先声明再赋值。
	var sc *sched.Sched
	var weight func(*sched.Task) int
	if cfg.Experiment != nil && cfg.Enforcer == "sched_ext" {
		weight = experimentWeight
	}
	onStart := taskStarter(lc, func(id, agent string) { sc.SetAgent(id, agent) },
		func(id string, d time.Duration, peak int64) {
			if err := sc.Complete(id, d, peak); err != nil {
				slog.Error("任务完成落盘失败", "task", id, "err", err)
			}
		},
		func(id string) { _ = sc.Fail(id) }, weight)
	sc = sched.New(capR, onStart)
	if cfg.Experiment != nil && cfg.Experiment.Order == "fifo" {
		sc.UseFIFO()
	}
	tasks, err := st.LoadTasks()
	if err != nil {
		return fmt.Errorf("恢复任务表: %w", err)
	}
	sc.Restore(tasks, st.PutTask)
	if cfg.Experiment == nil {
		estimates, err := st.LoadRoleEstimates()
		if err != nil {
			return err
		}
		sc.UseRoleEstimates(estimates, st.PutTaskCompletion)
	}

	// Enforcer：把调度类别落到内核（4.7）。sched_ext 需要先 `make scx` 并
	// `sudo bin/scx_tianshu` 把策略挂上；没挂上就回退到 cgroup 权重，保证
	// tianshud 在没加载策略的机器上也能跑。noop 用于无 root 的开发。
	var enf sched.Enforcer
	switch cfg.Enforcer {
	case "cgroup":
		enf = sched.NewCgroupEnforcer()
	case "sched_ext":
		scx := sched.NewScxEnforcer()
		if !scx.Ready() {
			slog.Warn("sched_ext 策略没加载（先 sudo bin/scx_tianshu），暂回退 cgroup 权重")
			enf = sched.NewCgroupEnforcer()
		} else {
			// 清掉遗留的分类，再由 syncClasses 为当前存活的 Agent 重填。
			if err := scx.Clear(); err != nil {
				slog.Warn("sched_ext: 清空 cg_class 失败，回退 cgroup 权重", "err", err)
				enf = sched.NewCgroupEnforcer()
			} else {
				enf = scx
			}
		}
	default:
		enf = sched.NoopEnforcer{}
	}
	// PSI 反馈门：内存压力超阈值时暂停准入（4.5）。
	gate := sched.NewPressureGate()
	if cfg.Experiment == nil || cfg.Experiment.Admission {
		sc.SetAdmitGate(gate.AdmitAllowed)
	}
	fb := feedback{
		list: lc.List, suspend: lc.Suspend, resume: lc.Resume,
		enforcer: enf, gate: gate,
		pressurePath: filepath.Join(cgm.Root, "memory.pressure"),
	}

	if err := lc.Recover(); err != nil {
		return fmt.Errorf("收养 Agent: %w", err)
	}

	// 重新关联任务的根 Agent，避免已有进程被重复准入。
	roots := map[string]*acb.ACB{}
	for _, a := range lc.List() {
		if a.TaskID != "" && a.Parent == "" {
			roots[a.TaskID] = a
		}
	}
	for _, t := range sc.List() {
		if t.State != sched.Running {
			continue
		}
		a := roots[t.ID]
		if a == nil || a.State == acb.Failed {
			if err := sc.Fail(t.ID); err != nil {
				return err
			}
			continue
		}
		sc.SetAgent(t.ID, a.ID)
		limit := 10 * time.Minute
		if t.TimeoutS > 0 {
			limit = time.Duration(t.TimeoutS) * time.Second
		}
		go func(t *sched.Task, a *acb.ACB) {
			var err error
			remaining := time.Until(a.Created.Add(limit))
			if (a.State == acb.Exited && a.ExitReason == "done") || (a.State != acb.Exited && waitTerminal(lc, a.ID, remaining) == acb.Exited) {
				err = sc.Complete(t.ID, time.Since(a.Created), taskMemoryPeak(lc, a.ID))
			} else {
				err = sc.Fail(t.ID)
			}
			if err != nil {
				slog.Error("恢复任务终态失败", "task", t.ID, "err", err)
			}
		}(t, a)
	}

	// 活跃监听者探测：避免两个 tianshud 抢同一 socket。
	if c, err := net.Dial("unix", cfg.Socket); err == nil {
		_ = c.Close()
		return fmt.Errorf("%s 上已经有 tianshud 在运行", cfg.Socket)
	}
	l, err := api.NewListener(cfg.Socket)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Socket, err)
	}
	defer func() { _ = l.Close() }()
	// 通信总线（第 7 章）：消息先落 SQLite 再投递，重启恢复未投递；
	// recv 阻塞/唤醒经回调改 ACB 状态（THINKING→WAITING→READY）。
	switch enf.Name() {
	case "cgroup":
		fb.restoreWeight = cgm.SetCPUWeight
	case "sched_ext":
		fb.restoreWeight = func(id string, weight int) error {
			return enf.SetClass(filepath.Join(cgm.Root, id), classForWeight(weight))
		}
	}

	mb, err := bus.NewMemBus(
		bus.WithLog(bus.NewStoreLog(st)),
		bus.WithRecvWait(lc.BeginRecvWait),
	)
	if err != nil {
		return fmt.Errorf("bus: %w", err)
	}
	// 监督者重启 Agent 时把它在途的消息放回信箱（场景一崩溃后不再丢活）。
	lc.OnRestart = func(id string) {
		if n := mb.Requeue(id); n > 0 {
			slog.Info("重启前放回在途消息", "agent", id, "n", n)
		}
	}
	srv := api.NewServerWithDeps(lc, sc, st, mb)
	srv.Events = obs.NewHub()
	toolService, closeTools, err := openTools(cfg, st, inputs, srv.Events)
	if err != nil {
		return err
	}
	defer closeTools()
	bridge, stopBPF, err := startBPF(cfg, st, srv.Events, toolService.Audit.RecordEvent) // 设了 TIANSHU_BPF_PIN 才接 eBPF
	if err != nil {
		return err
	}
	defer stopBPF()
	// 任务树（8.7 节）：运行时事件和内核事件按任务、Agent、步骤、工具调用、进程存进 data_dir/trace.db
	defer openTrace(cfg.DataDir, cgm.Root, st, srv.Events, toolService.Executor, bridge)()
	// 上下文段和视图落盘在数据目录的 ctx/ 下（6.9 节第 1、2 步），没人引用的段过了宽限期后台回收。
	ctxm, err := ctxmgr.Open(filepath.Join(cfg.DataDir, "ctx"))
	if err != nil {
		return fmt.Errorf("打开上下文存储: %w", err)
	}
	defer func() { _ = ctxm.Close() }()
	ctxm.StartGC(time.Minute, ctxmgr.DefaultGrace)
	if err := applyContextConfig(ctxm, cfg.Context); err != nil {
		return err
	}
	toolService.Results = ctxm
	srv.Tools = toolService
	// 模型网关（4.6 节）：与工具结果共用同一个上下文管理器，结果段才能映射进视图。
	gw, err := gateway.New(cfg.Gateway, srv.Events)
	if err != nil {
		return fmt.Errorf("模型网关: %w", err)
	}
	srv.LLM = &api.LLMService{Gateway: gw, Ctx: toolService.Results, SummaryBackend: cfg.Context.SummaryBackend}

	// 退出时停止采样协程，再关闭其使用的存储。
	workers := make(chan struct{})
	defer func() { cancel(); <-workers }()
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	go func() {
		defer close(workers)
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				lc.RefreshAll()
				fb.syncClasses()
				if cfg.Experiment == nil || cfg.Experiment.Admission {
					fb.step()
				}
				for _, id := range sc.Admit() {
					slog.Info("sched: task admitted", "task", id)
				}
			}
		}
	}()

	slog.Info("tianshud 已启动", "version", version.Version, "socket", cfg.Socket,
		"enforcer", enf.Name(), "enforcer_requested", cfg.Enforcer, "cap_cpu", capR.CPU, "cgroup", cgm.Root)
	if err := api.Serve(l, srv.Handler()); err != nil && (ctx.Err() == nil || !errors.Is(err, net.ErrClosed)) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// taskStarter 将真实程序放进任务对应的 Agent。旧请求省略 program 时继续按 est 模拟。
func taskStarter(lc *lifecycle.Manager, bind func(string, string),
	complete func(id string, d time.Duration, peak int64), fail func(id string), weights ...func(*sched.Task) int) sched.OnStart {
	return func(t *sched.Task) {
		argv := t.Program
		if len(argv) == 0 {
			argv = []string{"sleep", fmt.Sprintf("%g", t.Est)}
		}
		quota := acb.Quota{MemMax: agentMemMax(t)}
		if len(weights) > 0 && weights[0] != nil {
			quota.CPUWeight = weights[0](t)
		}
		a, err := lc.Spawn(lifecycle.SpawnRequest{Role: t.Role, Policy: "default", Quota: quota, TaskID: t.ID, Workdir: t.Workdir, Cmd: argv})
		if err != nil {
			fail(t.ID)
			slog.Warn("sched: spawn for task failed", "task", t.ID, "err", err)
			return
		}
		bind(t.ID, a.ID)
		go func(taskID, agentID string, started time.Time) {
			limit := 10 * time.Minute
			if t.TimeoutS > 0 {
				limit = time.Duration(t.TimeoutS) * time.Second
			}
			st := waitTerminal(lc, agentID, limit)
			elapsed := time.Since(started)
			switch st {
			case acb.Exited:
				complete(taskID, elapsed, taskMemoryPeak(lc, agentID))
			default:
				fail(taskID)
			}
		}(t.ID, a.ID, time.Now())
	}
}

// waitTerminal 轮询到 EXITED/FAILED（第 1 周不引入事件总线）。
func waitTerminal(lc *lifecycle.Manager, id string, max time.Duration) acb.State {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		a, err := lc.Get(id)
		if err != nil {
			return acb.Failed
		}
		switch a.State {
		case acb.Exited:
			if a.ExitReason != "done" {
				return acb.Failed
			}
			return acb.Exited
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := lc.Kill(id, "timeout"); err != nil {
		slog.Error("task timeout cleanup", "agent", id, "err", err)
	} else {
		state := acb.Exited
		if _, err := lc.Wait(id, &state, 5*time.Second); err != nil {
			slog.Error("waiting for timeout cleanup", "agent", id, "err", err)
		}
	}
	return acb.Failed
}

func taskMemoryPeak(lc *lifecycle.Manager, id string) int64 {
	a, err := lc.Get(id)
	if err != nil {
		slog.Warn("读取任务峰值内存失败", "agent", id, "err", err)
		return 0
	}
	return a.Usage.MemPeak
}

// agentMemMax 是任务 Agent 的 memory.max：只取调用方显式声明的内存需求。
// 按角色历史估出来的需求只参与准入，不设硬上限（0 表示不限）。
func agentMemMax(t *sched.Task) int64 {
	if t.MemEstimated {
		return 0
	}
	return int64(t.Demand.Mem)
}
