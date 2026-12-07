//go:build linux

package ebpf

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

func TestKernelDev(t *testing.T) {
	// stat 里 253:2 的 st_dev 是 64770，内核 s_dev 是 253<<20|2
	if got := kernelDev(unix.Mkdev(253, 2)); got != 253<<20|2 {
		t.Fatalf("kernelDev = %d", got)
	}
	if unix.Mkdev(253, 2) != 64770 {
		t.Fatalf("用户态编码和 stat 对不上：%d", unix.Mkdev(253, 2))
	}
}

func TestDecodeLSM(t *testing.T) {
	b := make([]byte, 64)
	le := binary.LittleEndian
	le.PutUint64(b[0:], 7)
	le.PutUint64(b[8:], 37216)
	le.PutUint64(b[16:], 253<<20|2)
	le.PutUint64(b[24:], 1875361)
	le.PutUint32(b[32:], 4242)
	le.PutUint32(b[36:], LSMConnect)
	copy(b[40:44], []byte{127, 0, 0, 1})
	le.PutUint16(b[44:], 2)
	binary.BigEndian.PutUint16(b[46:], 18999)
	copy(b[48:], "curl")
	e, err := DecodeLSM(b)
	if err != nil {
		t.Fatal(err)
	}
	if e.Cgroup != 37216 || e.Ino != 1875361 || e.PID != 4242 || e.Addr != "127.0.0.1" || e.Port != 18999 || e.Comm != "curl" {
		t.Fatalf("解错了：%+v", e)
	}
	if KindName(true, e.Kind) != "lsm.connect_denied" {
		t.Fatal(KindName(true, e.Kind))
	}
	if _, err := DecodeLSM(b[:10]); err == nil {
		t.Fatal("太短应当报错")
	}
}

func TestDecodeObs(t *testing.T) {
	b := make([]byte, 176)
	le := binary.LittleEndian
	le.PutUint64(b[8:], 99)
	le.PutUint32(b[16:], 12)
	le.PutUint32(b[20:], ObsExit)
	le.PutUint32(b[24:], 3<<8)
	copy(b[32:], "sh")
	copy(b[48:], "/tmp/x")
	e, err := DecodeObs(b)
	if err != nil {
		t.Fatal(err)
	}
	if e.Cgroup != 99 || e.PID != 12 || e.Val != 3<<8 || e.Comm != "sh" || e.Path != "/tmp/x" || KindName(false, e.Kind) != "proc.exit" {
		t.Fatalf("解错了：%+v", e)
	}
}
