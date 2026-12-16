package sandbox_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"tianshu/internal/sandbox"
)

// TestE3L3Bench 是正式 E3 的 L3 两档（表 9.1）：冷启动、从金快照恢复，每档 TIANSHU_E3_N 次（默认 20），
// 每一次一行写进 TIANSHU_E3_RAW（exp,config,seed,metric,i,value），轮次编号取 TIANSHU_E3_SEED。
// 三个量：ready_ms（起 Firecracker 到 tsagent 应答，和 TestVMPoolL3 同口径）、mem_mb（Firecracker 进程 RSS）、
// release_ms（Release 销毁所用时间；ready_ms + release_ms 和 L1、Docker「起来、退出」的口径可比）。
// 没设 TIANSHU_E3_RAW 时跳过，不进 make check。
//
//	TIANSHU_E3_RAW=/tmp/e3-raw.csv TIANSHU_E3_SEED=1 TIANSHU_TEST_FIRECRACKER=… TIANSHU_TEST_KERNEL=… \
//	TIANSHU_TEST_ROOTFS=… go test -count=1 -run ^TestE3L3Bench$ ./internal/sandbox
func TestE3L3Bench(t *testing.T) {
	out := os.Getenv("TIANSHU_E3_RAW")
	if out == "" {
		t.Skip("设置 TIANSHU_E3_RAW 才跑 E3 的 L3 测量")
	}
	n, _ := strconv.Atoi(os.Getenv("TIANSHU_E3_N"))
	if n <= 0 {
		n = 20
	}
	seed := os.Getenv("TIANSHU_E3_SEED")
	if seed == "" {
		seed = "0"
	}
	p := poolFixture(t)
	p.Size = 0 // 不让后台补池和测量抢 CPU：每一次都是现场冷启动或现场从快照恢复
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	fh, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fh.Close(); err != nil {
			t.Error(err)
		}
	}()
	if st, _ := fh.Stat(); st.Size() == 0 {
		if _, err := fmt.Fprintln(fh, "exp,config,seed,metric,i,value"); err != nil {
			t.Fatal(err)
		}
	}
	row := func(config, metric string, i int, v float64) {
		if _, err := fmt.Fprintf(fh, "E3,%s,%s,%s,%d,%.4f\n", config, seed, metric, i, v); err != nil {
			t.Fatal(err)
		}
	}
	measure := func(config string, boot func() (*sandbox.VM, error)) {
		var ready []float64
		for i := range n {
			vm, err := boot()
			if err != nil {
				t.Fatal(err)
			}
			r := float64(vm.Ready.Microseconds()) / 1000
			mb := rssMB(t, vm)
			start := time.Now()
			if err := p.Release(vm); err != nil {
				t.Fatal(err)
			}
			row(config, "ready_ms", i, r)
			row(config, "mem_mb", i, mb)
			row(config, "release_ms", i, float64(time.Since(start).Microseconds())/1000)
			ready = append(ready, r)
		}
		t.Logf("%s：%d 次，ready 中位 %.1f ms", config, n, median(ready))
	}
	measure("L3-cold", func() (*sandbox.VM, error) { return p.ColdBoot(ctx) })
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	measure("L3-restore", func() (*sandbox.VM, error) { return p.Restore(ctx, p.Golden()) })
}
