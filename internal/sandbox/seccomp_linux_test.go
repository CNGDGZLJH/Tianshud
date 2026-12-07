package sandbox

import (
	"testing"

	"golang.org/x/sys/unix"
)

// eval 是经典 BPF 的最小解释器，只支持过滤器里用到的指令，用来逐条核对判决。
func eval(t *testing.T, prog []unix.SockFilter, arch, nr, arg0 uint32) uint32 {
	t.Helper()
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		f := prog[pc]
		switch f.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			acc = map[uint32]uint32{offNr: nr, offArch: arch, offArg0: arg0}[f.K]
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K:
			pc += int(map[bool]uint8{true: f.Jt, false: f.Jf}[acc == f.K])
		case unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K:
			pc += int(map[bool]uint8{true: f.Jt, false: f.Jf}[acc >= f.K])
		case unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			pc += int(map[bool]uint8{true: f.Jt, false: f.Jf}[acc&f.K != 0])
		case unix.BPF_RET | unix.BPF_K:
			return f.K
		default:
			t.Fatalf("未知指令 %#x", f.Code)
		}
	}
	t.Fatal("过滤器没有返回")
	return 0
}

func TestSeccompVerdicts(t *testing.T) {
	prog, err := seccompProgram()
	if err != nil {
		t.Skip(err)
	}
	eperm := uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	enosys := uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS))
	cases := []struct {
		name          string
		arch, nr, arg uint32
		want          uint32
	}{
		{"read 放行", auditArch, unix.SYS_READ, 0, unix.SECCOMP_RET_ALLOW},
		{"execve 放行", auditArch, unix.SYS_EXECVE, 0, unix.SECCOMP_RET_ALLOW},
		{"mount 拒绝", auditArch, unix.SYS_MOUNT, 0, eperm},
		{"ptrace 拒绝", auditArch, unix.SYS_PTRACE, 0, eperm},
		{"unshare 拒绝", auditArch, unix.SYS_UNSHARE, 0, eperm},
		{"bpf 拒绝", auditArch, unix.SYS_BPF, 0, eperm},
		{"普通 clone 放行", auditArch, unix.SYS_CLONE, unix.CLONE_VM | unix.CLONE_THREAD, unix.SECCOMP_RET_ALLOW},
		{"clone 新用户命名空间拒绝", auditArch, unix.SYS_CLONE, unix.CLONE_NEWUSER, eperm},
		{"clone 新挂载命名空间拒绝", auditArch, unix.SYS_CLONE, unix.CLONE_NEWNS | uint32(unix.SIGCHLD), eperm},
		{"clone3 退回 clone", auditArch, unix.SYS_CLONE3, 0, enosys},
		{"其他架构直接杀", auditArch ^ 1, unix.SYS_READ, 0, unix.SECCOMP_RET_KILL_PROCESS},
	}
	if x32Bit != 0 {
		cases = append(cases, struct {
			name          string
			arch, nr, arg uint32
			want          uint32
		}{"x32 ABI 拒绝", auditArch, x32Bit | unix.SYS_READ, 0, eperm})
	}
	for _, c := range cases {
		if got := eval(t, prog, c.arch, c.nr, c.arg); got != c.want {
			t.Errorf("%s：得到 %#x，想要 %#x", c.name, got, c.want)
		}
	}
	for _, nr := range deniedSyscalls() {
		if got := eval(t, prog, auditArch, nr, 0); got != eperm {
			t.Errorf("系统调用 %d 没被拒绝：%#x", nr, got)
		}
	}
}

func TestSeccompFile(t *testing.T) {
	f, err := seccompFile()
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	prog, _ := seccompProgram()
	if st.Size() != int64(8*len(prog)) {
		t.Fatalf("过滤器文件 %d 字节，想要 %d", st.Size(), 8*len(prog))
	}
}
