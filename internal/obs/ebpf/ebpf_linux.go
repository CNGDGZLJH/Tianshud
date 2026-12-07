//go:build linux

// Package ebpf 加载 bpf/ 下的 LSM 和观测程序，维护它们的表，读它们的 ring buffer（规划书 8.3、8.7 节）。
//
// 不引入 cilium/ebpf：程序由系统自带的 bpftool 加载、挂接并固定在 bpffs 上
// （bpftool prog loadall OBJ DIR/progs pinmaps DIR/maps autoattach），本包只用 bpf(2) 的
// BPF_OBJ_GET、BPF_MAP_UPDATE_ELEM、BPF_MAP_DELETE_ELEM、BPF_OBJ_GET_INFO_BY_FD 和 mmap 读 ring buffer。
// 命令号和结构布局对照 openEuler 24.03 的 /usr/include/linux/bpf.h。
//
// 负责人：王浩（安南代为实现）。
package ebpf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// enum bpf_cmd（linux/bpf.h）
const (
	cmdMapUpdateElem  = 2
	cmdMapDeleteElem  = 3
	cmdObjGet         = 7
	cmdObjGetInfoByFD = 15
)

// DefaultPin 是固定程序和表的 bpffs 目录。
const DefaultPin = "/sys/fs/bpf/tianshu"

func bpf(cmd int, attr unsafe.Pointer, size uintptr) (uintptr, error) {
	r, _, errno := unix.Syscall(unix.SYS_BPF, uintptr(cmd), uintptr(attr), size)
	runtime.KeepAlive(attr)
	if errno != 0 {
		return 0, errno
	}
	return r, nil
}

// Map 是一个固定在 bpffs 上的 BPF 表。
type Map struct {
	fd int
}

// OpenMap 用 BPF_OBJ_GET 打开固定的表。
func OpenMap(path string) (*Map, error) {
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	// struct { __aligned_u64 pathname; __u32 bpf_fd; __u32 file_flags; ... }
	attr := struct {
		pathname uint64
		bpfFD    uint32
		flags    uint32
	}{pathname: uint64(uintptr(unsafe.Pointer(p)))}
	fd, err := bpf(cmdObjGet, unsafe.Pointer(&attr), unsafe.Sizeof(attr))
	runtime.KeepAlive(p)
	if err != nil {
		return nil, fmt.Errorf("ebpf: 打开 %s: %w", path, err)
	}
	return &Map{fd: int(fd)}, nil
}

// Close 关掉表的 fd，表本身仍固定在 bpffs 上。
func (m *Map) Close() error { return unix.Close(m.fd) }

// elemAttr 对应 BPF_MAP_*_ELEM 用的那段 bpf_attr。
type elemAttr struct {
	mapFD uint32
	_     uint32
	key   uint64
	value uint64
	flags uint64
}

// Update 写入一项（BPF_ANY）。
func (m *Map) Update(key, value []byte) error {
	attr := elemAttr{mapFD: uint32(m.fd), key: uint64(uintptr(unsafe.Pointer(&key[0]))), value: uint64(uintptr(unsafe.Pointer(&value[0])))}
	_, err := bpf(cmdMapUpdateElem, unsafe.Pointer(&attr), unsafe.Sizeof(attr))
	runtime.KeepAlive(key)
	runtime.KeepAlive(value)
	if err != nil {
		return fmt.Errorf("ebpf: 写表: %w", err)
	}
	return nil
}

// Delete 删掉一项；本来就没有时不算错。
func (m *Map) Delete(key []byte) error {
	attr := elemAttr{mapFD: uint32(m.fd), key: uint64(uintptr(unsafe.Pointer(&key[0])))}
	_, err := bpf(cmdMapDeleteElem, unsafe.Pointer(&attr), unsafe.Sizeof(attr))
	runtime.KeepAlive(key)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("ebpf: 删表项: %w", err)
	}
	return nil
}

// maxEntries 用 BPF_OBJ_GET_INFO_BY_FD 读表的 max_entries（struct bpf_map_info 的第 5 个 __u32）。
func (m *Map) maxEntries() (uint32, error) {
	var info [96]byte
	attr := struct {
		fd   uint32
		len  uint32
		info uint64
	}{fd: uint32(m.fd), len: uint32(len(info)), info: uint64(uintptr(unsafe.Pointer(&info[0])))}
	_, err := bpf(cmdObjGetInfoByFD, unsafe.Pointer(&attr), unsafe.Sizeof(attr))
	runtime.KeepAlive(&info)
	if err != nil {
		return 0, fmt.Errorf("ebpf: 读表信息: %w", err)
	}
	return binary.LittleEndian.Uint32(info[16:20]), nil
}

// Program 是 bpftool 固定在 Dir 下的一个目标文件：Dir/progs 放程序和挂接，Dir/maps 放表。
type Program struct {
	Dir string
}

// Load 加载并挂接 obj，固定到 dir（已有的先卸掉）。需要 root 和 bpftool。
func Load(obj, dir string) (*Program, error) {
	if _, err := os.Stat(obj); err != nil {
		return nil, fmt.Errorf("ebpf: 找不到 %s（先 make bpf）: %w", obj, err)
	}
	p := &Program{Dir: dir}
	if err := p.Unload(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ebpf: 建 %s: %w", dir, err)
	}
	out, err := exec.Command("bpftool", "prog", "loadall", obj, filepath.Join(dir, "progs"),
		"pinmaps", filepath.Join(dir, "maps"), "autoattach").CombinedOutput()
	if err != nil {
		_ = p.Unload()
		return nil, fmt.Errorf("ebpf: bpftool 加载 %s: %w: %s", obj, err, out)
	}
	return p, nil
}

// Unload 删掉固定的程序、挂接和表；挂接的固定文件删掉后程序随之脱开。
func (p *Program) Unload() error {
	if err := os.RemoveAll(p.Dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("ebpf: 卸载 %s: %w", p.Dir, err)
	}
	return nil
}

// Map 打开这个程序固定的一张表。
func (p *Program) Map(name string) (*Map, error) {
	return OpenMap(filepath.Join(p.Dir, "maps", name))
}

// CgroupID 是 cgroup v2 目录的 inode 号，即程序里 bpf_get_current_cgroup_id() 的值。
func CgroupID(dir string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return 0, fmt.Errorf("ebpf: 读 cgroup %s: %w", dir, err)
	}
	return st.Ino, nil
}

// kernelDev 把 stat 的 st_dev（用户态编码）换成内核 sb->s_dev 的编码（主设备号 << 20 | 次设备号）。
func kernelDev(dev uint64) uint64 {
	return uint64(unix.Major(dev))<<20 | uint64(unix.Minor(dev))
}

// InodeKey 是 deny_inode 表的键：内核设备号加 inode 号，各 8 字节小端。
func InodeKey(path string) ([]byte, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return nil, fmt.Errorf("ebpf: 读 %s: %w", path, err)
	}
	k := make([]byte, 16)
	binary.LittleEndian.PutUint64(k[0:], kernelDev(st.Dev))
	binary.LittleEndian.PutUint64(k[8:], st.Ino)
	return k, nil
}

func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, v)
	return b
}

var one = []byte{1}

// Manage 把 cgroup 加进（或移出）一张 managed 表。
func Manage(m *Map, cgroupDir string, on bool) error {
	id, err := CgroupID(cgroupDir)
	if err != nil {
		return err
	}
	if on {
		return m.Update(u64(id), one)
	}
	return m.Delete(u64(id))
}

// Deny 把 path 加进 deny_inode；path 是目录时连同下面的全部文件和子目录。返回加了几项。
func Deny(m *Map, path string) (int, error) {
	n := 0
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // 链接本身不用管，打开时内核看的是目标的 inode
		}
		k, err := InodeKey(p)
		if err != nil {
			return err
		}
		if err := m.Update(k, one); err != nil {
			return err
		}
		n++
		return nil
	})
	if err != nil {
		return n, fmt.Errorf("ebpf: 禁止 %s: %w", path, err)
	}
	return n, nil
}

// AllowV4 把 IPv4 地址加进 allow_v4（键是网络字节序的 4 个字节）。
func AllowV4(m *Map, ip net.IP) error {
	v4 := ip.To4()
	if v4 == nil {
		return fmt.Errorf("ebpf: %s 不是 IPv4 地址", ip)
	}
	return m.Update(v4, one)
}
