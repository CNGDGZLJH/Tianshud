// tianshud 是天枢的守护进程：在 Unix socket 上提供 HTTP 接口（规划书 1.3、2.5 节）。
//
// 负责人：刘金河。
// 用法：tianshud -config configs/dev.yaml
//
// 第 1 周组装 store → cgroup → lifecycle → supervisor → sched → api，
// 主循环每秒 RefreshAll + Admit；崩溃重启后 Recover 收养存量 Agent（M1 验收 5）。
package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/api"
	"tianshu/internal/bus"
	"tianshu/internal/cgroup"
	"tianshu/internal/config"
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
	if err := cgm.Ensure(); err != nil {
		return fmt.Errorf("cgroup ensure: %w", err)
	}

	lc := lifecycle.NewManager(st, cgm)
	_ = supervisor.New(lc, st, 3, time.Minute) // 钩子已接管 lc.OnFailed

	capR := sched.Resources{CPU: float64(runtime.NumCPU()), Mem: 1e15, LLM: 1e9, KV: 1e9, VM: 1e9}
	// sc 与 onStart 互相引用：先声明再赋值。
	var sc *sched.Sched
	onStart := taskStarter(lc,
		func(id string, d time.Duration) { _ = sc.Complete(id, d, 0) },
		func(id string) { _ = sc.Fail(id) })
	sc = sched.New(capR, onStart)

	// Enforcer：把调度类别落到内核（4.7）。sched_ext 路线第 3 周才有 ScxEnforcer，
	// 这里先按 cgroup 权重落地；noop 用于无 root 的开发。
	var enf sched.Enforcer
	switch cfg.Enforcer {
	case "cgroup":
		enf = sched.NewCgroupEnforcer()
	case "sched_ext":
		slog.Warn("sched_ext Enforcer 第 3 周实现，暂回退 cgroup 权重")
		enf = sched.NewCgroupEnforcer()
	default:
		enf = sched.NoopEnforcer{}
	}
	// PSI 反馈门：内存压力超阈值时暂停准入（4.5）。
	gate := sched.NewPressureGate()
	sc.SetAdmitGate(gate.AdmitAllowed)
	fb := feedback{
		list: lc.List, suspend: lc.Suspend, resume: lc.Resume,
		enforcer: enf, gate: gate,
		pressurePath: filepath.Join(cgm.Root, "memory.pressure"),
	}

	if err := lc.Recover(); err != nil {
		slog.Warn("recover 带病启动", "err", err) // 非致命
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
	mb, err := bus.NewMemBus(
		bus.WithLog(bus.NewStoreLog(st)),
		bus.WithWaitHooks(
			func(id string) { _ = lc.Transit(id, acb.Waiting, "bus-recv") },
			func(id string) { _ = lc.Transit(id, acb.Ready, "bus-wake") },
		),
	)
	if err != nil {
		return fmt.Errorf("bus: %w", err)
	}
	srv := api.NewServerWithDeps(lc, sc, st, mb)
	srv.Events = obs.NewHub()
	toolService, closeTools, err := openTools(cfg, st, inputs, srv.Events)
	if err != nil {
		return err
	}
	defer closeTools()
	srv.Tools = toolService
	// 模型网关（4.6 节）：与工具结果共用同一个上下文管理器，结果段才能映射进视图。
	gw, err := gateway.New(cfg.Gateway, srv.Events)
	if err != nil {
		return fmt.Errorf("模型网关: %w", err)
	}
	srv.LLM = &api.LLMService{Gateway: gw, Ctx: toolService.Results}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-stop
		slog.Info("收到退出信号，关闭监听（Agent 子进程继续运行，重启后收养）")
		_ = l.Close()
	}()

	// 主循环：1s tick 刷新用量 + PSI 反馈 + 准入。
	go func() {
		tk := time.NewTicker(time.Second)
		for range tk.C {
			lc.RefreshAll()
			fb.step()
			for _, id := range sc.Admit() {
				slog.Info("sched: task admitted", "task", id)
			}
		}
	}()

	slog.Info("tianshud 已启动", "version", version.Version, "socket", cfg.Socket,
		"enforcer", cfg.Enforcer, "cap_cpu", capR.CPU, "cgroup", cgm.Root)
	if err := api.Serve(l, srv.Handler()); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// taskStarter 是第 1 周的任务→进程接线：为任务起一个 sleep <ĉ> 的 L0 进程
// （经 lifecycle 进专属 cgroup），进程终态后回填 Complete/Fail。
// 第 2 周换成 gateway/mock_llm 驱动的真实 Agent。
func taskStarter(lc *lifecycle.Manager,
	complete func(id string, d time.Duration), fail func(id string)) sched.OnStart {
	return func(t *sched.Task) {
		est := t.Est
		if est <= 0 {
			est = 1
		}
		a, err := lc.Spawn(lifecycle.SpawnRequest{
			Role:   t.Role,
			Policy: "default",
			Cmd:    []string{"sleep", fmt.Sprintf("%g", est)},
		})
		if err != nil {
			slog.Warn("sched: spawn for task failed", "task", t.ID, "err", err)
			return
		}
		go func(taskID, agentID string, started time.Time) {
			st := waitTerminal(lc, agentID, 10*time.Minute)
			elapsed := time.Since(started)
			switch st {
			case acb.Exited:
				complete(taskID, elapsed)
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
			return acb.Exited
		case acb.Failed:
			return acb.Failed
		}
		time.Sleep(200 * time.Millisecond)
	}
	return acb.Failed
}
