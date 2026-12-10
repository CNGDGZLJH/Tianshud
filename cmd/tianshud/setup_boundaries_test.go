package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tianshu/internal/config"
	"tianshu/internal/sched"
)

// 实验参数的边界必须在创建 cgroup 之前被拒绝。
func TestExperimentValidationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, group, order string
		mem                int64
		valid              bool
	}{
		{"合法零预算", "tianshu-bench-abcd1234", "fifo", 0, true},
		{"合法上界", "tianshu-bench-abcd1234", "critical_path", (1 << 43) - 1, true},
		{"目录穿越", "../tianshu", "fifo", 1, false},
		{"未知排序", "tianshu-bench-abcd1234", "unknown", 1, false},
		{"负数", "tianshu-bench-abcd1234", "fifo", -1, false},
		{"移位溢出", "tianshu-bench-abcd1234", "fifo", 1 << 43, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateExperiment(&config.ExperimentConfig{Cgroup: tc.group, Order: tc.order, MemoryMiB: tc.mem})
			if (err == nil) != tc.valid {
				t.Fatalf("校验结果=%v，期望有效=%v", err, tc.valid)
			}
		})
	}
	for _, tc := range []struct {
		rank, est float64
		weight    int
	}{{4, 2, 800}, {2, 2, 100}, {1, 2, 100}} {
		if got := experimentWeight(&sched.Task{Rank: tc.rank, Est: tc.est}); got != tc.weight {
			t.Fatalf("权重=%d，期望=%d", got, tc.weight)
		}
	}
}

// 所有可能清理的目录均在本测试独占的 TempDir 下。
func TestL3RejectsMissingAssets(t *testing.T) {
	root := t.TempDir()
	sentinel := filepath.Join(root, "keep")
	if err := os.WriteFile(sentinel, []byte("保留"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataDir: root, L3: config.L3Config{Firecracker: filepath.Join(root, "missing-firecracker")}}
	runner, closeFn, err := openL3(cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "启动 L3 快照池") || runner != nil || closeFn != nil {
		t.Fatalf("缺少资产返回=%v %v", runner, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "保留" {
		t.Fatalf("影响池外文件: %q %v", data, err)
	}
}

func TestBashAuditRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "keep")
	if err := os.WriteFile(target, []byte("原始内容"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "bash-exec.jsonl")); err != nil {
		t.Fatal(err)
	}
	runner, err := openBashRunner(&config.Config{DataDir: root}, nil, nil)
	if err == nil {
		if runner != nil {
			_ = runner.log.Close()
		}
		t.Fatal("审计路径为符号链接应拒绝")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "原始内容" {
		t.Fatalf("目标被改写: %q %v", data, err)
	}
}
