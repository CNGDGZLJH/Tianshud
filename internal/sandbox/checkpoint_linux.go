package sandbox

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// L1 的检查点（规划书定义 5.1 的“沙箱状态”）：执行高风险命令之前，把 Agent 的工作目录
// 整份复制到 SnapshotRoot/<Agent>/<序号>（cp -a --reflink=auto，支持的文件系统上不占额外空间）。
// 规划书原写的是保存 overlay 的上层目录；目录副本的效果相同，回滚时不用处理 overlay 的 whiteout，
// 也不影响同一任务里其他 Agent 经宿主读到的文件。

func (r *BashRunner) checkpoint(agent, work string) (string, error) {
	base := filepath.Join(r.SnapshotRoot, agent)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("sandbox: 建快照目录: %w", err)
	}
	dst := filepath.Join(base, fmt.Sprintf("%d-%d", time.Now().UnixNano(), r.seq.Add(1)))
	if out, err := exec.Command("cp", "-a", "--reflink=auto", "--", work, dst).CombinedOutput(); err != nil {
		_ = os.RemoveAll(dst)
		return "", fmt.Errorf("sandbox: 复制工作目录做快照: %w: %s", err, out)
	}
	r.prune(base)
	return dst, nil
}

// prune 每个 Agent 只留最近 Keep 份快照。
func (r *BashRunner) prune(base string) {
	keep := r.Keep
	if keep <= 0 {
		keep = 3
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return snapOrder(names[i]) < snapOrder(names[j]) })
	for _, n := range names[:max(len(names)-keep, 0)] {
		_ = os.RemoveAll(filepath.Join(base, n))
	}
}

func snapOrder(name string) int64 {
	n, _ := strconv.ParseInt(strings.SplitN(name, "-", 2)[0], 10, 64)
	return n
}

func (r *BashRunner) ownsSnapshot(agent, snap string) bool {
	if r.SnapshotRoot == "" || snap == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(r.SnapshotRoot, agent), filepath.Clean(snap))
	if err != nil || rel == "." || strings.Contains(rel, "/") || strings.HasPrefix(rel, "..") {
		return false
	}
	i, err := os.Lstat(snap)
	return err == nil && i.IsDir()
}

// restore 先把快照复制到工作目录旁边，再互换，最后删掉旧的；快照本身保留，可以再回滚一次。
func (r *BashRunner) restore(work, snap string) error {
	tmp := work + ".restore"
	old := work + ".old"
	_ = os.RemoveAll(tmp)
	_ = os.RemoveAll(old)
	if out, err := exec.Command("cp", "-a", "--reflink=auto", "--", snap, tmp).CombinedOutput(); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("复制快照: %w: %s", err, out)
	}
	if err := os.Rename(work, old); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("移开当前工作目录: %w", err)
	}
	if err := os.Rename(tmp, work); err != nil {
		_ = os.Rename(old, work)
		return fmt.Errorf("换回快照: %w", err)
	}
	return os.RemoveAll(old)
}

// destructive 判断这次执行是不是“破坏性操作”（5.4 节表里那一行）：
// 执行前至少 4 个文件，执行后少了一半以上（包括整个目录被删空）。
// hide 是沙箱里盖住的相对路径（hiddenEntries 在执行前算出，任意深度；"." 表示整个工作目录），
// 命令碰不到它们，前后都不计入。只跳过顶层的名字时，子目录里盖住的 .git、fs.never 的目录
// 文件一多，删光其余文件也到不了一半，回滚就不触发（12.16 补审发现）。
func destructive(snap, work string, hide []string) (lost, total int, bad bool) {
	before := countFiles(snap, hide)
	if before < 4 {
		return 0, before, false
	}
	after := countFiles(work, hide)
	lost = max(before-after, 0)
	return lost, before, lost*2 > before
}

func countFiles(dir string, hide []string) int {
	if slices.Contains(hide, ".") {
		return 0
	}
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if rel, rerr := filepath.Rel(dir, p); rerr == nil && rel != "." && slices.Contains(hide, rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}
