// SPDX-License-Identifier: GPL-2.0
/* bpf/lsm_tianshu.bpf.c：第三层拦截（规划书 8.3 节、代码 8.2）。
 *
 * 只对 managed 表里的 cgroup（天枢的 Agent）生效，和 L1 沙箱、Landlock 是否生效无关：
 *   lsm/file_open       打开 deny_inode 表里的文件（按设备号加 inode 号认，改名、硬链接也躲不过）→ -EPERM
 *   lsm/socket_connect  IPv4 目的地址不在 allow_v4 表里 → -EPERM；IPv6 一律 -EPERM；
 *                       Unix socket 等其他地址族放行（Agent 要经 Unix socket 找 tianshud）
 *   lsm/socket_sendmsg  同一条地址规则，管不经 connect、在 sendto/sendmsg 里直接带目的地址的发送
 *                       （没连接的 UDP、TCP Fast Open）；没带地址的照旧放行，它们在 connect 时已经查过
 * 每次拒绝往 lsm_events 写一条记录，由用户态翻译成审计日志。负责人：王浩（安南代为实现）。
 */
#include "build/vmlinux.h"
#include "tianshu_bpf.h"

char LICENSE[] SEC("license") = "GPL";

#define EPERM 1
#define AF_INET 2
#define AF_INET6 10

struct inode_key {
	__u64 dev; /* 内核内部的设备号编码：主设备号 << 20 | 次设备号 */
	__u64 ino;
};

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 4096);
	__type(key, __u64); /* cgroup id（cgroup v2 目录的 inode 号） */
	__type(value, __u8);
} managed SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 4096);
	__type(key, struct inode_key);
	__type(value, __u8);
} deny_inode SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 1024);
	__type(key, __u32); /* IPv4 地址，网络字节序 */
	__type(value, __u8);
} allow_v4 SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 1 << 16);
} lsm_events SEC(".maps");

enum { LSM_FILE = 1, LSM_CONNECT = 2 };

/* 和 internal/obs/ebpf 里的 LSMEvent 逐字节对应 */
struct ts_lsm_event {
	__u64 ts;
	__u64 cgroup;
	__u64 dev;
	__u64 ino;
	__u32 pid;
	__u32 kind;
	__u32 addr; /* IPv4，网络字节序；IPv6 时为 0 */
	__u16 family;
	__u16 port; /* 网络字节序 */
	char comm[16];
};

static __always_inline void report(__u64 cg, __u32 kind, __u64 dev, __u64 ino, __u16 family, __u32 addr, __u16 port)
{
	struct ts_lsm_event *e = bpf_ringbuf_reserve(&lsm_events, sizeof(*e), 0);
	if (!e)
		return;
	e->ts = bpf_ktime_get_ns();
	e->cgroup = cg;
	e->dev = dev;
	e->ino = ino;
	e->pid = bpf_get_current_pid_tgid() >> 32;
	e->kind = kind;
	e->addr = addr;
	e->family = family;
	e->port = port;
	bpf_get_current_comm(e->comm, sizeof(e->comm));
	bpf_ringbuf_submit(e, 0);
}

/* int file_open(struct file *file)：ctx[0] 是 file，ctx[1] 是前面的 LSM 程序给出的返回值 */
SEC("lsm/file_open")
int tianshu_file_open(unsigned long long *ctx)
{
	struct file *file = (struct file *)ctx[0];
	int ret = (int)ctx[1];
	if (ret)
		return ret;
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct inode_key k = {};
	k.ino = file->f_inode->i_ino;
	k.dev = file->f_inode->i_sb->s_dev;
	if (!bpf_map_lookup_elem(&deny_inode, &k))
		return 0;
	report(cg, LSM_FILE, k.dev, k.ino, 0, 0, 0);
	return -EPERM;
}

/* int socket_connect(struct socket *sock, struct sockaddr *address, int addrlen)：ctx[3] 是前面的返回值 */
SEC("lsm/socket_connect")
int tianshu_socket_connect(unsigned long long *ctx)
{
	struct sockaddr *sa = (struct sockaddr *)ctx[1];
	int ret = (int)ctx[3];
	if (ret)
		return ret;
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct sockaddr_in sin = {};
	bpf_probe_read_kernel(&sin, sizeof(sin), sa);
	if (sin.sin_family == AF_INET6) {
		report(cg, LSM_CONNECT, 0, 0, AF_INET6, 0, sin.sin_port);
		return -EPERM;
	}
	if (sin.sin_family != AF_INET)
		return 0;
	__u32 addr = sin.sin_addr.s_addr;
	if (bpf_map_lookup_elem(&allow_v4, &addr))
		return 0;
	report(cg, LSM_CONNECT, 0, 0, AF_INET, addr, sin.sin_port);
	return -EPERM;
}

/* int socket_sendmsg(struct socket *sock, struct msghdr *msg, int size)：ctx[3] 是前面的返回值。
 * 12.16 补审发现：只挂 socket_connect 时，UDP 不 connect、直接 sendto 就能把数据发到任意地址，
 * 第三层单独生效时（第二层没有网络命名空间）挡不住。msg_name 已由系统调用复制到内核里。 */
SEC("lsm/socket_sendmsg")
int tianshu_socket_sendmsg(unsigned long long *ctx)
{
	struct msghdr *msg = (struct msghdr *)ctx[1];
	int ret = (int)ctx[3];
	if (ret)
		return ret;
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	void *name = 0;
	bpf_probe_read_kernel(&name, sizeof(name), &msg->msg_name);
	if (!name)
		return 0;
	struct sockaddr_in sin = {};
	bpf_probe_read_kernel(&sin, sizeof(sin), name);
	if (sin.sin_family == AF_INET6) {
		report(cg, LSM_CONNECT, 0, 0, AF_INET6, 0, sin.sin_port);
		return -EPERM;
	}
	if (sin.sin_family != AF_INET)
		return 0;
	__u32 addr = sin.sin_addr.s_addr;
	if (bpf_map_lookup_elem(&allow_v4, &addr))
		return 0;
	report(cg, LSM_CONNECT, 0, 0, AF_INET, addr, sin.sin_port);
	return -EPERM;
}
