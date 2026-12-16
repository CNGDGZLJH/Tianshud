package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestCheckpointCost 量 L1 检查点（5.2.5 节）在不同工作目录规模下的耗时：打检查点（cp -a --reflink=auto
// 加 prune）、破坏性判定（前后各数一遍文件）、回滚（restore），以及整次 bash 调用带不带检查点的差。
// 只在设了 TIANSHU_CKPT_BENCH_OUT（CSV 路径）时运行；工作目录建在 TIANSHU_CKPT_DIR 下
// （默认 os.TempDir()，openEuler 上 /tmp 是 tmpfs，要量磁盘就指到 /var/tmp）。
// 设 TIANSHU_TEST_BWRAP=1 时另外量端到端的 bash 调用（真起 bwrap，执行 true）。
//
//	TIANSHU_CKPT_BENCH_OUT=ckpt.csv TIANSHU_CKPT_DIR=/var/tmp/ckpt TIANSHU_TEST_BWRAP=1 \
//	  go test -count=1 -v -timeout 30m ./internal/sandbox -run TestCheckpointCost
func TestCheckpointCost(t *testing.T) {
	out := os.Getenv("TIANSHU_CKPT_BENCH_OUT")
	if out == "" {
		t.Skip("设 TIANSHU_CKPT_BENCH_OUT=<csv> 才量检查点耗时")
	}
	base := os.Getenv("TIANSHU_CKPT_DIR")
	if base == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp(base, "ckpt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	fsType := "unknown"
	if b, err := exec.Command("stat", "-f", "-c", "%T", base).Output(); err == nil {
		fsType = strings.TrimSpace(string(b))
	}
	iters := 10
	bwrap := os.Getenv("TIANSHU_TEST_BWRAP") == "1"

	type workload struct {
		name  string
		files int
		size  int    // 每个文件的字节数
		src   string // 非空：复制这个真实目录
	}
	loads := []workload{
		{name: "scene-toolz", src: "../../scenarios/swe/repos/toolz"},
		{name: "100x8KiB", files: 100, size: 8 << 10},
		{name: "1000x8KiB", files: 1000, size: 8 << 10},
		{name: "10000x4KiB", files: 10000, size: 4 << 10},
		{name: "1000x100KiB", files: 1000, size: 100 << 10},
		{name: "200x1MiB", files: 200, size: 1 << 20},
	}
	host, _ := os.Hostname()
	var rows []string
	rows = append(rows, "fs,workload,files,bytes,stage,iter,ms,host")
	for _, w := range loads {
		root := filepath.Join(base, w.name, "work")
		repo := filepath.Join(root, "task-1", "repo")
		if w.src != "" {
			if err := os.MkdirAll(filepath.Dir(repo), 0o755); err != nil {
				t.Fatal(err)
			}
			if b, err := exec.Command("cp", "-a", w.src, repo).CombinedOutput(); err != nil {
				t.Fatalf("复制 %s：%v %s", w.src, err, b)
			}
		} else {
			fill(t, repo, w.files, w.size)
		}
		nfiles := countFiles(repo, nil)
		nbytes := dirBytes(repo)
		r := &BashRunner{Root: root, Lookup: func(string) (string, error) { return repo, nil },
			SnapshotRoot: filepath.Join(base, w.name, "snap")}
		rec := func(stage string, i int, d time.Duration) {
			rows = append(rows, fmt.Sprintf("%s,%s,%d,%d,%s,%d,%.3f,%s", fsType, w.name, nfiles, nbytes, stage, i,
				float64(d.Microseconds())/1000, host))
		}
		// 先热身一轮（把 Keep 份快照填满，之后每次 checkpoint 都包含 prune 删一份旧的）
		for i := -3; i < iters; i++ {
			t0 := time.Now()
			snap, err := r.checkpoint("a-1", repo)
			if err != nil {
				t.Fatal(err)
			}
			t1 := time.Now()
			if _, _, bad := destructive(snap, repo, nil); bad {
				t.Fatal("没删文件却判成破坏性操作")
			}
			t2 := time.Now()
			if err := r.restore(repo, snap); err != nil {
				t.Fatal(err)
			}
			t3 := time.Now()
			if i >= 0 {
				rec("checkpoint", i, t1.Sub(t0))
				rec("judge", i, t2.Sub(t1))
				rec("restore", i, t3.Sub(t2))
			}
		}
		if bwrap {
			for i := -1; i < iters; i++ {
				s := Spec{Agent: "a-1", Level: L1, Policy: "coder", Cmd: []string{"bash", "true", "rw"}, Timeout: 20 * time.Second}
				t0 := time.Now()
				if _, err := r.Run(context.Background(), s); err != nil {
					t.Fatal(err)
				}
				t1 := time.Now()
				res, err := r.RunWithSnapshot(context.Background(), s)
				if err != nil {
					t.Fatal(err)
				}
				if res.RolledBack {
					t.Fatal("true 被判成破坏性操作")
				}
				t2 := time.Now()
				if i >= 0 {
					rec("bash_plain", i, t1.Sub(t0))
					rec("bash_snapshot", i, t2.Sub(t1))
				}
			}
		}
		summary := func(stage string) string {
			var v []float64
			for _, row := range rows {
				f := strings.Split(row, ",")
				if f[1] == w.name && f[4] == stage {
					var x float64
					_, _ = fmt.Sscan(f[6], &x)
					v = append(v, x)
				}
			}
			if len(v) == 0 {
				return "-"
			}
			sort.Float64s(v)
			return fmt.Sprintf("%.1f", v[len(v)/2])
		}
		t.Logf("%s %s：%d 个文件 %.1f MiB；中位 checkpoint %s ms、judge %s ms、restore %s ms、bash 不带/带检查点 %s/%s ms",
			fsType, w.name, nfiles, float64(nbytes)/(1<<20), summary("checkpoint"), summary("judge"), summary("restore"),
			summary("bash_plain"), summary("bash_snapshot"))
		_ = os.RemoveAll(filepath.Join(base, w.name))
	}
	if err := os.WriteFile(out, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fill 在 dir 下建 n 个 size 字节的随机内容文件，每 100 个一个子目录。
func fill(t *testing.T, dir string, n, size int) {
	t.Helper()
	buf := make([]byte, size)
	for i := 0; i < n; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("d%03d", i/100))
		if i%100 == 0 {
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = rand.Read(buf)
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f%05d.dat", i)), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			n += info.Size()
		}
		return nil
	})
	return n
}
