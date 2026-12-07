//go:build linux

package sandbox

import "golang.org/x/sys/unix"

const auditArch = unix.AUDIT_ARCH_X86_64

// x32Bit：x86_64 上 x32 ABI 的系统调用号带这一位，一律拒绝。
const x32Bit = 0x40000000
