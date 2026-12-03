package sandbox

import (
	"encoding/binary"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// 通用 bash 的 seccomp 过滤器（规划书 5.2 节代码 5.1 的“默认放行、黑名单拒绝”）。
// 不引入 libseccomp：直接拼经典 BPF，交给 bwrap --seccomp。bwrap 在 exec 目标命令前加载，
// 加载后不可撤销，子进程全部继承。

// deniedSyscalls 一律返回 EPERM。名单照代码 5.1，另加按句柄打开文件、kexec_file_load、userfaultfd。
func deniedSyscalls() []uint32 {
	return []uint32{
		unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_PTRACE,
		unix.SYS_KEXEC_LOAD, unix.SYS_KEXEC_FILE_LOAD, unix.SYS_INIT_MODULE, unix.SYS_FINIT_MODULE,
		unix.SYS_DELETE_MODULE, unix.SYS_BPF, unix.SYS_PERF_EVENT_OPEN, unix.SYS_REBOOT,
		unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_SETNS, unix.SYS_UNSHARE,
		unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_OPEN_BY_HANDLE_AT,
		unix.SYS_USERFAULTFD,
	}
}

// cloneNamespaces 是 clone 的 flags 里新建命名空间的那几位：沙箱里不许再建命名空间逃逸。
const cloneNamespaces = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS |
	unix.CLONE_NEWIPC | unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

// seccomp_data 的偏移：nr 在 0，arch 在 4，args[0] 在 16（小端取低 32 位）。
const (
	offNr   = 0
	offArch = 4
	offArg0 = 16
)

func stmt(code uint16, k uint32) unix.SockFilter { return unix.SockFilter{Code: code, K: k} }
func jump(code uint16, k uint32, jt, jf uint8) unix.SockFilter {
	return unix.SockFilter{Code: code, Jt: jt, Jf: jf, K: k}
}

// seccompProgram 生成过滤器。arch 不符直接杀进程，防止换 ABI 绕过名单。
// clone3 的参数在用户内存里，BPF 看不到，返回 ENOSYS 让 libc 退回 clone，再按 flags 检查。
func seccompProgram() ([]unix.SockFilter, error) {
	if auditArch == 0 {
		return nil, fmt.Errorf("sandbox: seccomp 过滤器不支持当前架构")
	}
	const (
		ld   = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq  = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge  = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		jset = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret  = unix.BPF_RET | unix.BPF_K
	)
	allow := stmt(ret, unix.SECCOMP_RET_ALLOW)
	eperm := stmt(ret, unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM))
	enosys := stmt(ret, unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS))
	kill := stmt(ret, unix.SECCOMP_RET_KILL_PROCESS)

	denied := deniedSyscalls()
	// 布局：[0]ld arch [1]jeq arch [2]kill [3]ld nr [4]x32 检查 [5]clone3 [6]clone
	// [7..7+n) 名单 [7+n]allow [8+n]eperm [9+n]enosys [10+n]ld arg0 [11+n]jset [12+n]allow [13+n]eperm
	n := len(denied)
	ePerm, eNosys, cloneArgs := 8+n, 9+n, 10+n
	at := func(from, to int) uint8 { return uint8(to - from - 1) }
	p := []unix.SockFilter{
		stmt(ld, offArch),
		jump(jeq, auditArch, 1, 0),
		kill,
		stmt(ld, offNr),
	}
	if x32Bit != 0 {
		p = append(p, jump(jge, x32Bit, at(4, ePerm), 0))
	} else {
		p = append(p, jump(jeq, 0xffffffff, 0, 0)) // 占位，保持下标一致
	}
	p = append(p, jump(jeq, unix.SYS_CLONE3, at(5, eNosys), 0))
	p = append(p, jump(jeq, unix.SYS_CLONE, at(6, cloneArgs), 0))
	for i, nr := range denied {
		p = append(p, jump(jeq, nr, at(7+i, ePerm), 0))
	}
	p = append(p, allow, eperm, enosys,
		stmt(ld, offArg0),
		jump(jset, cloneNamespaces, 1, 0),
		allow, eperm)
	if len(p) > 255 {
		return nil, fmt.Errorf("sandbox: seccomp 过滤器过长")
	}
	return p, nil
}

// seccompFile 把过滤器写进一个匿名内存文件，作为 bwrap --seccomp 读取的 fd。
func seccompFile() (*os.File, error) {
	prog, err := seccompProgram()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 0, 8*len(prog))
	for _, f := range prog {
		buf = binary.LittleEndian.AppendUint16(buf, f.Code)
		buf = append(buf, f.Jt, f.Jf)
		buf = binary.LittleEndian.AppendUint32(buf, f.K)
	}
	fd, err := unix.MemfdCreate("tianshu-seccomp", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("sandbox: 创建 seccomp 内存文件: %w", err)
	}
	f := os.NewFile(uintptr(fd), "tianshu-seccomp")
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("sandbox: 写 seccomp 过滤器: %w", err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("sandbox: 回到 seccomp 过滤器开头: %w", err)
	}
	return f, nil
}
