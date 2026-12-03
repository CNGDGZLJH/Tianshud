//go:build linux

package ebpf

import (
	"encoding/binary"
	"fmt"
	"net"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ring buffer 记录头（linux/bpf.h 的 BPF_RINGBUF_*）
const (
	ringBusyBit    = 1 << 31
	ringDiscardBit = 1 << 30
	ringHdrSize    = 8
)

// RingBuf 按内核文档 Documentation/bpf/ringbuf.rst 的布局读 BPF_MAP_TYPE_RINGBUF：
// 第 0 页是消费者位置（可写），第 1 页是生产者位置，之后是两遍映射的数据区（只读）。
type RingBuf struct {
	m    *Map
	cons []byte
	prod []byte
	size uint64
}

// OpenRingBuf 映射一张 ring buffer 表。
func OpenRingBuf(m *Map) (*RingBuf, error) {
	n, err := m.maxEntries()
	if err != nil {
		return nil, err
	}
	page := unix.Getpagesize()
	cons, err := unix.Mmap(m.fd, 0, page, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("ebpf: 映射消费者页: %w", err)
	}
	prod, err := unix.Mmap(m.fd, int64(page), page+2*int(n), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Munmap(cons)
		return nil, fmt.Errorf("ebpf: 映射数据区: %w", err)
	}
	return &RingBuf{m: m, cons: cons, prod: prod, size: uint64(n)}, nil
}

// Close 解除映射。
func (r *RingBuf) Close() error {
	e1 := unix.Munmap(r.prod)
	e2 := unix.Munmap(r.cons)
	if e1 != nil {
		return e1
	}
	return e2
}

func (r *RingBuf) consPos() *uint64 { return (*uint64)(unsafe.Pointer(&r.cons[0])) }
func (r *RingBuf) prodPos() *uint64 { return (*uint64)(unsafe.Pointer(&r.prod[0])) }

// Drain 取出当前已提交的全部记录，每条交给 fn（数据是拷贝）。
func (r *RingBuf) Drain(fn func([]byte)) int {
	page := uint64(unix.Getpagesize())
	n := 0
	cons := atomic.LoadUint64(r.consPos())
	for {
		prod := atomic.LoadUint64(r.prodPos())
		if cons >= prod {
			break
		}
		off := page + cons&(r.size-1)
		hdr := atomic.LoadUint32((*uint32)(unsafe.Pointer(&r.prod[off])))
		if hdr&ringBusyBit != 0 {
			break // 生产者还没提交完
		}
		length := uint64(hdr &^ (ringBusyBit | ringDiscardBit))
		if hdr&ringDiscardBit == 0 {
			data := make([]byte, length)
			copy(data, r.prod[off+ringHdrSize:off+ringHdrSize+length])
			fn(data)
			n++
		}
		cons += (length + ringHdrSize + 7) &^ 7
		atomic.StoreUint64(r.consPos(), cons)
	}
	return n
}

// Wait 等到有数据或超时，返回是否有数据。
func (r *RingBuf) Wait(timeout time.Duration) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(r.m.fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, int(timeout.Milliseconds()))
	if err != nil && err != unix.EINTR {
		return false, fmt.Errorf("ebpf: 等 ring buffer: %w", err)
	}
	return n > 0, nil
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// LSM 事件种类，和 bpf/lsm_tianshu.bpf.c 一致。
const (
	LSMFile    = 1
	LSMConnect = 2
)

// LSMEvent 是 lsm_events 里的一条拒绝记录（struct ts_lsm_event，64 字节）。
type LSMEvent struct {
	TimeNS uint64 `json:"ts_ns"`
	Cgroup uint64 `json:"cgroup"`
	Dev    uint64 `json:"dev,omitempty"`
	Ino    uint64 `json:"ino,omitempty"`
	PID    uint32 `json:"pid"`
	Kind   uint32 `json:"kind"`
	Addr   string `json:"addr,omitempty"`
	Family uint16 `json:"family,omitempty"`
	Port   uint16 `json:"port,omitempty"`
	Comm   string `json:"comm"`
}

// DecodeLSM 解出一条 LSM 事件。
func DecodeLSM(b []byte) (LSMEvent, error) {
	if len(b) < 64 {
		return LSMEvent{}, fmt.Errorf("ebpf: LSM 事件只有 %d 字节", len(b))
	}
	le := binary.LittleEndian
	e := LSMEvent{
		TimeNS: le.Uint64(b[0:]), Cgroup: le.Uint64(b[8:]), Dev: le.Uint64(b[16:]), Ino: le.Uint64(b[24:]),
		PID: le.Uint32(b[32:]), Kind: le.Uint32(b[36:]), Family: le.Uint16(b[44:]),
		Port: binary.BigEndian.Uint16(b[46:]), Comm: cstr(b[48:64]),
	}
	if e.Family == 2 {
		e.Addr = net.IP(b[40:44]).String()
	}
	return e, nil
}

// 观测事件种类，和 bpf/obs.bpf.c 一致。
const (
	ObsExec      = 1
	ObsExit      = 2
	ObsOpenWrite = 3
	ObsOOMVictim = 4
)

// ObsEvent 是 obs_events 里的一条记录（struct obs_event，176 字节）。
type ObsEvent struct {
	TimeNS uint64 `json:"ts_ns"`
	Cgroup uint64 `json:"cgroup"`
	PID    uint32 `json:"pid"`
	Kind   uint32 `json:"kind"`
	Val    int32  `json:"val"` // exit：内核 exit_code（退出码 << 8 | 信号）；open：标志
	Comm   string `json:"comm"`
	Path   string `json:"path,omitempty"`
}

// DecodeObs 解出一条观测事件。
func DecodeObs(b []byte) (ObsEvent, error) {
	if len(b) < 176 {
		return ObsEvent{}, fmt.Errorf("ebpf: 观测事件只有 %d 字节", len(b))
	}
	le := binary.LittleEndian
	return ObsEvent{
		TimeNS: le.Uint64(b[0:]), Cgroup: le.Uint64(b[8:]), PID: le.Uint32(b[16:]), Kind: le.Uint32(b[20:]),
		Val: int32(le.Uint32(b[24:])), Comm: cstr(b[32:48]), Path: cstr(b[48:176]),
	}, nil
}

// KindName 给事件种类起个名字，写日志和面板用。
func KindName(lsm bool, kind uint32) string {
	if lsm {
		switch kind {
		case LSMFile:
			return "lsm.file_denied"
		case LSMConnect:
			return "lsm.connect_denied"
		}
	} else {
		switch kind {
		case ObsExec:
			return "proc.exec"
		case ObsExit:
			return "proc.exit"
		case ObsOpenWrite:
			return "file.open_write"
		case ObsOOMVictim:
			return "oom.victim"
		}
	}
	return fmt.Sprintf("unknown.%d", kind)
}
