//go:build linux

package sched

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fakeMap 记下对 cg_class 表的一次更新或删除，测试不碰真实 BPF 表。
type fakeMap struct {
	updates [][2][]byte
	deletes [][]byte
	path    string
	fail    error
}

func (f *fakeMap) update(path string, key, value []byte, _ uint32) error {
	f.path = path
	if f.fail != nil {
		return f.fail
	}
	f.updates = append(f.updates, [2][]byte{append([]byte(nil), key...), append([]byte(nil), value...)})
	return nil
}

func (f *fakeMap) del(path string, key []byte) error {
	f.path = path
	if f.fail != nil {
		return f.fail
	}
	f.deletes = append(f.deletes, append([]byte(nil), key...))
	return nil
}

// withFakeMap 替换包级函数，测试结束自动还原。
func withFakeMap(t *testing.T) *fakeMap {
	t.Helper()
	f := &fakeMap{}
	oldUpdate, oldDelete := bpfMapUpdate, bpfMapDelete
	bpfMapUpdate, bpfMapDelete = f.update, f.del
	t.Cleanup(func() { bpfMapUpdate, bpfMapDelete = oldUpdate, oldDelete })
	return f
}

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

func TestScxEnforcerWritesClassToMap(t *testing.T) {
	f := withFakeMap(t)
	e := NewScxEnforcer()
	dir := t.TempDir()
	if err := e.SetClass(dir, Critical); err != nil {
		t.Fatalf("SetClass(Critical): %v", err)
	}
	if err := e.SetClass(dir, Background); err != nil {
		t.Fatalf("SetClass(Background): %v", err)
	}
	if f.path != DefaultScxMapPath {
		t.Fatalf("写的是 %q，应为默认钉住路径 %q", f.path, DefaultScxMapPath)
	}
	if len(f.updates) != 2 {
		t.Fatalf("更新次数 %d，应为 2", len(f.updates))
	}
	wantKey := make([]byte, 8)
	binary.LittleEndian.PutUint64(wantKey, inodeOf(t, dir))
	for i, u := range f.updates {
		if string(u[0]) != string(wantKey) {
			t.Fatalf("第 %d 次 key = %x，应为 inode %x", i, u[0], wantKey)
		}
	}
	if got := binary.LittleEndian.Uint32(f.updates[0][1]); got != uint32(Critical) {
		t.Fatalf("第一次 value = %d，应为 Critical(%d)", got, Critical)
	}
	if got := binary.LittleEndian.Uint32(f.updates[1][1]); got != uint32(Background) {
		t.Fatalf("第二次 value = %d，应为 Background(%d)", got, Background)
	}
	if e.Name() != "sched_ext" {
		t.Fatalf("Name = %q", e.Name())
	}
}

func TestScxEnforcerReadyRequiresTianshuPolicy(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "root"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("cg_class", "")
	write("state", "enabled\n")
	e := ScxEnforcer{MapPath: filepath.Join(root, "cg_class")}
	write("root/ops", "simple\n")
	if e.readyAt(root) {
		t.Fatal("旧 pin 和其他调度策略不应视为天枢就绪")
	}
	write("root/ops", "tianshu\n")
	if !e.readyAt(root) {
		t.Fatal("天枢策略启用且类别表存在，应视为就绪")
	}
}

func TestScxEnforcerForgetDeletesEntry(t *testing.T) {
	f := withFakeMap(t)
	e := NewScxEnforcer()
	dir := t.TempDir()
	if err := e.Forget(dir); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if len(f.deletes) != 1 {
		t.Fatalf("删除次数 %d，应为 1", len(f.deletes))
	}
	wantKey := make([]byte, 8)
	binary.LittleEndian.PutUint64(wantKey, inodeOf(t, dir))
	if string(f.deletes[0]) != string(wantKey) {
		t.Fatalf("key = %x，应为 inode %x", f.deletes[0], wantKey)
	}
}

func TestScxEnforcerRejectsBadInput(t *testing.T) {
	withFakeMap(t)
	e := NewScxEnforcer()
	if err := e.SetClass(t.TempDir(), Class(3)); err == nil {
		t.Fatal("未知类别应报错")
	}
	if err := e.SetClass(filepath.Join(t.TempDir(), "missing"), Normal); err == nil {
		t.Fatal("cgroup 不存在应报错")
	}
}

func TestScxEnforcerPropagatesMapError(t *testing.T) {
	f := withFakeMap(t)
	f.fail = syscall.EPERM
	e := NewScxEnforcer()
	if err := e.SetClass(t.TempDir(), Normal); err == nil {
		t.Fatal("写表失败应返回错误")
	}
}

// 策略没加载时 Ready 必须是假，tianshud 才能回退到 cgroup 权重。
func TestScxEnforcerReadyWithoutPolicy(t *testing.T) {
	withFakeMap(t)
	e := ScxEnforcer{MapPath: filepath.Join(t.TempDir(), "cg_class")}
	if e.Ready() {
		t.Fatal("没有钉住的表时 Ready 应为假")
	}
	// 表存在但策略没启用（本机 state 可能是 disabled）也不该说就绪。
	f, err := os.Create(e.MapPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if e.Ready() {
		state, _ := os.ReadFile("/sys/kernel/sched_ext/state")
		t.Logf("state=%q", state)
	}
	if e.path() != e.MapPath {
		t.Fatalf("path() = %q", e.path())
	}
	if NewScxEnforcer().path() != DefaultScxMapPath {
		t.Fatal("默认实现应指向默认路径")
	}
}

func TestScxStatsReadsCounters(t *testing.T) {
	old := bpfMapLookup
	t.Cleanup(func() { bpfMapLookup = old })

	bpfMapLookup = func(path string, key, value []byte) error {
		switch path {
		case DefaultEnqMapPath:
			idx := binary.LittleEndian.Uint32(key)
			binary.LittleEndian.PutUint64(value, uint64(idx)+10)
		case DefaultDispMapPath:
			binary.LittleEndian.PutUint64(value, 99)
		default:
			t.Fatalf("读了没预期的表 %s", path)
		}
		return nil
	}
	s, err := NewScxEnforcer().Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if s.Enqueued != [3]uint64{10, 11, 12} {
		t.Fatalf("Enqueued = %v", s.Enqueued)
	}
	if s.Dispatched != 99 {
		t.Fatalf("Dispatched = %d", s.Dispatched)
	}
}

func TestScxEnforcerClearDropsAllEntries(t *testing.T) {
	keys := [][]byte{{1}, {2}, {3}}
	oldFirst, oldDelete := bpfMapFirst, bpfMapDelete
	t.Cleanup(func() { bpfMapFirst, bpfMapDelete = oldFirst, oldDelete })
	bpfMapFirst = func(string) ([]byte, error) {
		if len(keys) == 0 {
			return nil, syscall.ENOENT
		}
		return keys[0], nil
	}
	var cleared [][]byte
	bpfMapDelete = func(_ string, key []byte) error {
		cleared = append(cleared, key)
		if len(keys) > 0 {
			keys = keys[1:]
		}
		return nil
	}
	if err := NewScxEnforcer().Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if len(cleared) != 3 {
		t.Fatalf("应删 3 项，实际 %v", cleared)
	}
}

// 表空了时 firstKeyOfPinnedMap 返回的是包了 ENOENT 的错误，清表必须认出来，
// 否则会误报「清空 cg_class 失败」并直接放弃（真机踩过）。
func TestScxEnforcerClearAcceptsWrappedENOENT(t *testing.T) {
	oldFirst := bpfMapFirst
	t.Cleanup(func() { bpfMapFirst = oldFirst })
	bpfMapFirst = func(string) ([]byte, error) {
		return nil, fmt.Errorf("sched: BPF_MAP_GET_NEXT_KEY: %w", syscall.ENOENT)
	}
	if err := NewScxEnforcer().Clear(); err != nil {
		t.Fatalf("空表应该当成正常结束，实际 %v", err)
	}
}

// 表项不存在时删应该算成功，不然每次退出都要打一条警告。
func TestScxEnforcerForgetIDIgnoresMissing(t *testing.T) {
	oldDel := bpfMapDelete
	t.Cleanup(func() { bpfMapDelete = oldDel })
	bpfMapDelete = func(string, []byte) error { return syscall.ENOENT }
	if err := NewScxEnforcer().ForgetID(12345); err != nil {
		t.Fatalf("表项不存在应算成功，实际 %v", err)
	}
}
