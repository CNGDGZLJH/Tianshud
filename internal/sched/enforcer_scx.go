//go:build linux

// enforcer_scx.go 是 Enforcer 的路线一、二实现（规划书 4.7 代码 4.2）：
// 把调度类别写进 bpf/sched_tianshu.bpf.c 的 cg_class 表，键是 cgroup 目录
// 的 inode 号（cgroup id），值是 sched.Class。
//
// 表由 bpf/scx_tianshu.c 在加载策略时钉在 /sys/fs/bpf/tianshu/cg_class 上，
// 这里只负责打开、更新、删除，不碰 struct_ops 的加载细节。
//
// 不引第三方依赖：更新钉住的 BPF map 只需要 bpf(2)，golang.org/x/sys/unix
// 已经是仓库现有依赖。
package sched

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// 三张表被钉住的路径，和 bpf/scx_tianshu.c 里的 MAP_PIN/ENQ_PIN/DISP_PIN 一致。
const (
	DefaultScxMapPath  = "/sys/fs/bpf/tianshu/cg_class"
	DefaultEnqMapPath  = "/sys/fs/bpf/tianshu/nr_enq"
	DefaultDispMapPath = "/sys/fs/bpf/tianshu/nr_dispatch"
)

// ScxStats 是策略侧的三类入队次数和总派发次数，E1 实验出图要用。
type ScxStats struct {
	Enqueued   [3]uint64 // 下标是 Class：0 关键、1 普通、2 后台
	Dispatched uint64
}

// Stats 读统计表。Enqueued[i] 是第 i 类任务的入队次数；Dispatched 是派发
// 总次数（后台队列的节拍就是按它算的）。
func (e ScxEnforcer) Stats() (ScxStats, error) {
	var s ScxStats
	for i := range s.Enqueued {
		key := make([]byte, 4)
		binary.LittleEndian.PutUint32(key, uint32(i))
		val := make([]byte, 8)
		if err := bpfMapLookup(DefaultEnqMapPath, key, val); err != nil {
			return ScxStats{}, fmt.Errorf("sched: 读 nr_enq[%d]: %w", i, err)
		}
		s.Enqueued[i] = binary.LittleEndian.Uint64(val)
	}
	key := make([]byte, 4)
	val := make([]byte, 8)
	if err := bpfMapLookup(DefaultDispMapPath, key, val); err != nil {
		return ScxStats{}, fmt.Errorf("sched: 读 nr_dispatch: %w", err)
	}
	s.Dispatched = binary.LittleEndian.Uint64(val)
	return s, nil
}

// ScxEnforcer 往 cg_class 表写「cgroup inode → 类别」。MapPath 为空时用
// DefaultScxMapPath。
type ScxEnforcer struct {
	MapPath string
}

// NewScxEnforcer 返回指向默认钉住路径的实现。
func NewScxEnforcer() ScxEnforcer {
	return ScxEnforcer{MapPath: DefaultScxMapPath}
}

func (e ScxEnforcer) Name() string { return "sched_ext" }

func (e ScxEnforcer) path() string {
	if e.MapPath == "" {
		return DefaultScxMapPath
	}
	return e.MapPath
}

// SetClass 把 cgroupPath 的 inode 号映射到类别 c。cgroupPath 是绝对路径，
// 如 /sys/fs/cgroup/tianshu/a-1。
func (e ScxEnforcer) SetClass(cgroupPath string, c Class) error {
	if c > Background {
		return fmt.Errorf("sched: 未知调度类别 %d", c)
	}
	id, err := cgroupID(cgroupPath)
	if err != nil {
		return err
	}
	key := make([]byte, 8)
	binary.LittleEndian.PutUint64(key, id)
	val := make([]byte, 4)
	binary.LittleEndian.PutUint32(val, uint32(c))
	if err := bpfMapUpdate(e.path(), key, val, 0); err != nil {
		return fmt.Errorf("sched: 写 cg_class[%d]=%d: %w", id, c, err)
	}
	return nil
}

// Forget 按 cgroup 路径摘表项。Agent 退出后目录常已被删，这里会 stat 失败，
// 需要按 inode 删时用 ForgetID。
func (e ScxEnforcer) Forget(cgroupPath string) error {
	id, err := cgroupID(cgroupPath)
	if err != nil {
		return err
	}
	return e.ForgetID(id)
}

// ForgetID 按 inode 号直接删表项，不依赖 cgroup 目录还在。表项不存在也算成功。
func (e ScxEnforcer) ForgetID(id uint64) error {
	key := make([]byte, 8)
	binary.LittleEndian.PutUint64(key, id)
	if err := bpfMapDelete(e.path(), key); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("sched: 删 cg_class[%d]: %w", id, err)
	}
	return nil
}

// Ready 检查类别表和正在运行的天枢策略，用于启动时选择执行器。
func (e ScxEnforcer) Ready() bool {
	return e.readyAt("/sys/kernel/sched_ext")
}

func (e ScxEnforcer) readyAt(root string) bool {
	if _, err := os.Stat(e.path()); err != nil {
		return false
	}
	state, err := os.ReadFile(filepath.Join(root, "state"))
	if err != nil || strings.TrimSpace(string(state)) != "enabled" {
		return false
	}
	ops, err := os.ReadFile(filepath.Join(root, "root", "ops"))
	return err == nil && strings.TrimSpace(string(ops)) == "tianshu"
}

// CgroupID 返回 cgroup 目录的 inode 号，也就是内核对这个 cgroup 的 id。
func CgroupID(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, fmt.Errorf("sched: stat %s: %w", path, err)
	}
	return st.Ino, nil
}

// cgroupID 是包内的简写。
func cgroupID(path string) (uint64, error) { return CgroupID(path) }

// 测试里替换成假实现，避免单元测试需要 root 和真实 BPF 表。
var (
	bpfMapUpdate = updatePinnedMap
	bpfMapDelete = deletePinnedMap
	bpfMapLookup = lookupPinnedMap
	bpfMapFirst  = firstKeyOfPinnedMap
)

// bpfObjGetAttr 对应 union bpf_attr 里的 BPF_OBJ_GET 分支。
type bpfObjGetAttr struct {
	Pathname  uint64
	BpfFd     uint32
	FileFlags uint32
}

// bpfMapElemAttr 对应 BPF_MAP_UPDATE_ELEM / BPF_MAP_DELETE_ELEM 的分支。
// 两个分支前 24 字节布局相同，DELETE 不看 Value 和 Flags。
type bpfMapElemAttr struct {
	MapFD uint32
	_     uint32
	Key   uint64
	Value uint64
	Flags uint64
}

// bpfMapNextKeyAttr 对应 BPF_MAP_GET_NEXT_KEY 分支。
type bpfMapNextKeyAttr struct {
	MapFD   uint32
	_       uint32
	Key     uint64
	NextKey uint64
}

func bpfSyscall(cmd uintptr, attr unsafe.Pointer, size uintptr) (uintptr, error) {
	r, _, errno := unix.Syscall(unix.SYS_BPF, cmd, uintptr(attr), size)
	if errno != 0 {
		return 0, errno
	}
	return r, nil
}

// pinnedMapFD 用 BPF_OBJ_GET 打开钉在 bpffs 上的 map。
func pinnedMapFD(path string) (int, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, fmt.Errorf("sched: 路径 %s: %w", path, err)
	}
	attr := bpfObjGetAttr{Pathname: uint64(uintptr(unsafe.Pointer(p)))}
	fd, err := bpfSyscall(unix.BPF_OBJ_GET, unsafe.Pointer(&attr), unsafe.Sizeof(attr))
	if err != nil {
		return -1, fmt.Errorf("sched: 打开钉住的 map %s: %w", path, err)
	}
	return int(fd), nil
}

func updatePinnedMap(path string, key, value []byte, flags uint32) error {
	if len(key) == 0 || len(value) == 0 {
		return fmt.Errorf("sched: map key/value 不能为空")
	}
	fd, err := pinnedMapFD(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(unsafe.Pointer(&key[0]))),
		Value: uint64(uintptr(unsafe.Pointer(&value[0]))),
		Flags: uint64(flags),
	}
	if _, err := bpfSyscall(unix.BPF_MAP_UPDATE_ELEM, unsafe.Pointer(&attr), unsafe.Sizeof(attr)); err != nil {
		return fmt.Errorf("sched: BPF_MAP_UPDATE_ELEM: %w", err)
	}
	return nil
}

// deleteElemByFD 删一个已知 map fd 的表项。
func deleteElemByFD(fd int, key []byte) error {
	if len(key) == 0 {
		return fmt.Errorf("sched: map key 不能为空")
	}
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(unsafe.Pointer(&key[0]))),
	}
	if _, err := bpfSyscall(unix.BPF_MAP_DELETE_ELEM, unsafe.Pointer(&attr), unsafe.Sizeof(attr)); err != nil {
		return fmt.Errorf("sched: BPF_MAP_DELETE_ELEM: %w", err)
	}
	return nil
}

// Clear 清空 cg_class 表。tianshud 启动时调用一次：上次异常退出留下的表项
// 指向已经删掉的 cgroup，inode 号可能被新 cgroup 复用，留着会误判类别。
// 清完由 syncClasses 按当前活着的 Agent 重新填。
func (e ScxEnforcer) Clear() error {
	// 表很小（几个到几十个 Agent），直接「每次取第一项再删掉」最稳妥：
	// 哈希表删掉某项后 GET_NEXT_KEY(该项) 会返回 ENOENT，不能边删边迭代。
	for i := 0; i < 100000; i++ { // 防御：表异常时不要死循环
		key, err := bpfMapFirst(e.path())
		if errors.Is(err, unix.ENOENT) { // 表已空
			return nil
		}
		if err != nil {
			return err
		}
		if err := bpfMapDelete(e.path(), key); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
	}
	return fmt.Errorf("sched: 清表时迭代次数超限")
}

// firstKeyOfPinnedMap 返回表里的第一个键（GET_NEXT_KEY 传 NULL key）。
func firstKeyOfPinnedMap(path string) ([]byte, error) {
	fd, err := pinnedMapFD(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fd) }()

	cur := make([]byte, 8)
	attr := bpfMapNextKeyAttr{
		MapFD:   uint32(fd),
		NextKey: uint64(uintptr(unsafe.Pointer(&cur[0]))),
	}
	if _, err := bpfSyscall(unix.BPF_MAP_GET_NEXT_KEY, unsafe.Pointer(&attr), unsafe.Sizeof(attr)); err != nil {
		return nil, fmt.Errorf("sched: BPF_MAP_GET_NEXT_KEY: %w", err)
	}
	return cur, nil
}

func deletePinnedMap(path string, key []byte) error {
	if len(key) == 0 {
		return fmt.Errorf("sched: map key 不能为空")
	}
	fd, err := pinnedMapFD(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return deleteElemByFD(fd, key)
}

func lookupPinnedMap(path string, key, value []byte) error {
	if len(key) == 0 {
		return fmt.Errorf("sched: map key 不能为空")
	}
	fd, err := pinnedMapFD(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(unsafe.Pointer(&key[0]))),
		Value: uint64(uintptr(unsafe.Pointer(&value[0]))),
	}
	if _, err := bpfSyscall(unix.BPF_MAP_LOOKUP_ELEM, unsafe.Pointer(&attr), unsafe.Sizeof(attr)); err != nil {
		return fmt.Errorf("sched: BPF_MAP_LOOKUP_ELEM: %w", err)
	}
	return nil
}
