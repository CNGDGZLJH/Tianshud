package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/config"
	"tianshu/internal/sandbox"
	"tianshu/internal/store"
)

// openL3 按配置的 l3 一节起快照池（第 5 章），返回 L3 执行器和收尾函数。
// 池的目录（<dir>/pool）归 tianshud 私有，启动时清空：上一次运行留下的 VM 进程已随 tianshud 退出。
func openL3(cfg *config.Config, st *store.Store) (*sandbox.PoolRunner, func(), error) {
	c := cfg.L3
	dir := c.Dir
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, "l3")
	}
	// 只清自己建的 pool 子目录，配置里的 dir 写错成别的目录也不会被删
	dir, err := filepath.Abs(filepath.Join(dir, "pool"))
	if err != nil {
		return nil, nil, fmt.Errorf("L3 目录: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, nil, fmt.Errorf("清理 L3 目录: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("建 L3 目录: %w", err)
	}
	pool := &sandbox.VMPool{Firecracker: c.Firecracker, Kernel: c.Kernel, RootFS: c.RootFS, Dir: dir, Size: c.PoolSize, MemMiB: c.MemMiB}
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	if err := pool.Start(ctx); err != nil {
		cancel()
		return nil, nil, fmt.Errorf("启动 L3 快照池: %w", err)
	}
	slog.Info("L3 快照池就绪", "golden", pool.Golden(), "pool_size", c.PoolSize, "took", time.Since(start))
	runner := &sandbox.PoolRunner{
		Pool: pool, Keep: c.KeepSnapshots,
		Workdir: func(id string) (string, error) {
			a, err := st.GetACB(id)
			if err != nil {
				return "", err
			}
			return a.Workdir, nil
		},
		OnAcquire: func(agent string, vm *sandbox.VM, took time.Duration) {
			slog.Info("分配 microVM", "agent", agent, "took", took, "restored", vm.Restored, "idle", pool.Idle(),
				"cold_boots", pool.ColdBoots.Load(), "restores", pool.Restores.Load(), "hits", pool.Hits.Load(), "misses", pool.Misses.Load())
		},
		Alive: func(id string) bool {
			a, err := st.GetACB(id)
			return err == nil && a.State != acb.Exited && a.State != acb.Failed
		},
	}
	done := make(chan struct{})
	go func() { // Agent 退出后回收它的 microVM
		defer close(done)
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if dead := runner.Reap(); len(dead) > 0 {
					slog.Info("回收 microVM", "agents", dead)
				}
			}
		}
	}()
	return runner, func() {
		cancel()
		<-done
		if err := runner.Close(); err != nil {
			slog.Warn("关闭 L3 快照池", "err", err)
		}
	}, nil
}
