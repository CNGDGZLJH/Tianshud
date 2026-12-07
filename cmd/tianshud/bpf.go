package main

import (
	"context"
	"fmt"
	"os"

	"tianshu/internal/config"
	"tianshu/internal/obs"
	"tianshu/internal/obs/ebpf"
	"tianshu/internal/policy"
	"tianshu/internal/store"
)

// startBPF 在设了 TIANSHU_BPF_PIN 时把 tsbpf load 固定好的 eBPF 程序接上（规划书 8.3、8.7 节）：
// Agent 的 cgroup 自动受管，能力表的 fs.never、network.egress 填进 LSM 的表，内核事件发成 kernel.*。
// LSM 的拒绝经 audit 写进审计日志（tool-audit.jsonl）再广播。
// 没设时什么也不做，返回的 Bridge 为 nil。tianshud 自己不加载程序，所以不需要 bpftool。负责人：王浩（安南代为接入）。
func startBPF(cfg *config.Config, st *store.Store, hub *obs.Hub, audit func(obs.Event) error) (*ebpf.Bridge, func(), error) {
	pin := os.Getenv("TIANSHU_BPF_PIN")
	if pin == "" {
		return nil, func() {}, nil
	}
	dir := cfg.PoliciesDir
	if dir == "" {
		dir = "policies"
	}
	pol, err := policy.LoadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("eBPF 读能力表: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &ebpf.Bridge{Pin: pin, Hub: hub, List: st.ListACB, Never: pol.Never(), Egress: pol.Egress(), Audit: audit}
	if err := b.Start(ctx); err != nil {
		cancel()
		return nil, nil, fmt.Errorf("接上 eBPF（TIANSHU_BPF_PIN=%s）: %w", pin, err)
	}
	return b, cancel, nil
}
