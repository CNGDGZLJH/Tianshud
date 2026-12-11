package lifecycle

import (
	"path/filepath"
	"strings"
	"testing"

	"tianshu/internal/cgroup"
	"tianshu/internal/store"
)

// L2/L3 要求把 Agent 进程本身搬进容器或 microVM，当前只实现到 L1。
// Spawn 必须在建 cgroup 之前就拒绝，免得 ACB 记着 L3、进程却跑在宿主上。
func TestSpawnRejectsUnsupportedSandboxLevel(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// cgroup 根指向临时目录：被拒绝的请求不应该走到创建 cgroup 那一步。
	m := NewManager(st, &cgroup.Manager{Root: filepath.Join(t.TempDir(), "cg")})

	for _, level := range []int{-1, 4} {
		_, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"true"}, SandboxLevel: level})
		if err == nil || !strings.Contains(err.Error(), "不合法") {
			t.Fatalf("level=%d 期望“不合法”，得到 %v", level, err)
		}
	}
	for _, level := range []int{2, 3} {
		_, err := m.Spawn(SpawnRequest{Role: "worker", Cmd: []string{"true"}, SandboxLevel: level})
		if err == nil || !strings.Contains(err.Error(), "microVM") {
			t.Fatalf("level=%d 期望提示需要 microVM，得到 %v", level, err)
		}
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("被拒绝的 Spawn 不应留下 ACB，实际 %d 个", n)
	}
}
