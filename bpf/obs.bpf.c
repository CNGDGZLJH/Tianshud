// SPDX-License-Identifier: GPL-2.0
/* bpf/obs.bpf.c：内核观测探针（规划书 8.7 节）。只记 managed 表里的 cgroup（天枢的 Agent）。
 *
 *   tp_btf/sched_process_exec               工具调用里起了哪些程序
 *   tp_btf/sched_process_exit               进程退出和退出码（只记线程组组长）
 *   tracepoint/syscalls/sys_enter_openat    带写标志的打开（O_WRONLY、O_RDWR、O_CREAT、O_TRUNC）
 *   tp_btf/mark_victim                      OOM 选中了谁（按被选中进程所在的 cgroup 过滤）
 * 统一写进 obs_events 这个 ring buffer，每条带 cgroup id，由用户态翻译成 Agent。负责人：王浩（安南代为实现）。
 */
#include "build/vmlinux.h"
#include "tianshu_bpf.h"

char LICENSE[] SEC("license") = "GPL";

/* x86_64 的 open 标志（include/uapi/asm-generic/fcntl.h） */
#define O_WRONLY 00000001
#define O_RDWR 00000002
#define O_CREAT 00000100
#define O_TRUNC 00001000

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 4096);
	__type(key, __u64);
	__type(value, __u8);
} managed SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 1 << 20);
} obs_events SEC(".maps");

enum { OBS_EXEC = 1, OBS_EXIT = 2, OBS_OPEN_WRITE = 3, OBS_OOM_VICTIM = 4 };

/* 和 internal/obs/ebpf 里的 ObsEvent 逐字节对应 */
struct obs_event {
	__u64 ts;
	__u64 cgroup;
	__u32 pid;
	__u32 kind;
	__s32 val; /* exit：内核的 exit_code（退出码 << 8 | 信号）；open：标志；其余为 0 */
	__u32 pad;
	char comm[16];
	char path[128];
};

static __always_inline struct obs_event *start(__u64 cg, __u32 kind, __u32 pid)
{
	struct obs_event *e = bpf_ringbuf_reserve(&obs_events, sizeof(*e), 0);
	if (!e)
		return 0;
	e->ts = bpf_ktime_get_ns();
	e->cgroup = cg;
	e->pid = pid;
	e->kind = kind;
	e->val = 0;
	e->pad = 0;
	e->path[0] = 0;
	bpf_get_current_comm(e->comm, sizeof(e->comm));
	return e;
}

/* sched_process_exec(struct task_struct *p, pid_t old_pid, struct linux_binprm *bprm) */
SEC("tp_btf/sched_process_exec")
int obs_exec(unsigned long long *ctx)
{
	struct task_struct *p = (struct task_struct *)ctx[0];
	struct linux_binprm *bprm = (struct linux_binprm *)ctx[2];
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct obs_event *e = start(cg, OBS_EXEC, p->tgid);
	if (!e)
		return 0;
	bpf_probe_read_kernel_str(e->path, sizeof(e->path), bprm->filename);
	bpf_ringbuf_submit(e, 0);
	return 0;
}

/* sched_process_exit(struct task_struct *p) */
SEC("tp_btf/sched_process_exit")
int obs_exit(unsigned long long *ctx)
{
	struct task_struct *p = (struct task_struct *)ctx[0];
	if (p->pid != p->tgid)
		return 0;
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct obs_event *e = start(cg, OBS_EXIT, p->tgid);
	if (!e)
		return 0;
	e->val = p->exit_code;
	bpf_ringbuf_submit(e, 0);
	return 0;
}

SEC("tracepoint/syscalls/sys_enter_openat")
int obs_openat(struct trace_event_raw_sys_enter *ctx)
{
	long flags = (long)ctx->args[2];
	if (!(flags & (O_WRONLY | O_RDWR | O_CREAT | O_TRUNC)))
		return 0;
	__u64 cg = bpf_get_current_cgroup_id();
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct obs_event *e = start(cg, OBS_OPEN_WRITE, bpf_get_current_pid_tgid() >> 32);
	if (!e)
		return 0;
	e->val = (__s32)flags;
	bpf_probe_read_user_str(e->path, sizeof(e->path), (const void *)ctx->args[1]);
	bpf_ringbuf_submit(e, 0);
	return 0;
}

/* mark_victim(struct task_struct *task, uid_t uid)：当前进程是触发 OOM 的那个，不一定是被选中的 */
SEC("tp_btf/mark_victim")
int obs_oom_victim(unsigned long long *ctx)
{
	struct task_struct *task = (struct task_struct *)ctx[0];
	__u64 cg = task->cgroups->dfl_cgrp->kn->id;
	if (!bpf_map_lookup_elem(&managed, &cg))
		return 0;
	struct obs_event *e = start(cg, OBS_OOM_VICTIM, task->tgid);
	if (!e)
		return 0;
	bpf_probe_read_kernel_str(e->comm, sizeof(e->comm), task->comm);
	bpf_ringbuf_submit(e, 0);
	return 0;
}
