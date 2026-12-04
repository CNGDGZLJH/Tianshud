// SPDX-License-Identifier: GPL-2.0
/*
 * bpf/sched_tianshu.bpf.c：天枢的 Agent 感知 sched_ext 策略（规划书 4.8 代码 4.3）。
 *
 * 三个调度队列：关键路径、普通、后台，派发时按这个顺序取。一个任务属于
 * 哪个队列，由它所在 cgroup 的 inode 号查 cg_class 表决定；这张表由
 * tianshud 通过 internal/sched 的 ScxEnforcer 维护，加载器（bpf/scx_tianshu.c）
 * 把它钉在 /sys/fs/bpf/tianshu/cg_class。
 *
 * 不属于任何 Agent 的进程（sshd、tianshud 自己）查不到表项，按普通处理，
 * 这样策略出问题时系统不会失去响应。
 *
 * 编译：clang -target bpf -g -O2 -D__TARGET_ARCH_x86 -I bpf -c 本文件
 * 依赖 bpf/vmlinux.h（bpftool btf dump file /sys/kernel/btf/vmlinux format c）。
 */
#include "vmlinux.h"
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include <bpf/bpf_core_read.h>

/*
 * 6.18 的 vmlinux.h 不生成 kfunc 原型（bpftool 7.2 默认不导出），照 scx 的
 * common.bpf.h 的写法自己声明。函数名逐个对过本机 kernel/sched/ext.c。
 *
 * 规划书代码 4.3 用的 scx_bpf_select_cpu_dfl 在 6.18 已经被删掉了，所以这里
 * 不实现 select_cpu：动作交给内核默认处理，三队列的语义不受影响。
 */
extern void scx_bpf_dsq_insert(struct task_struct *p, u64 dsq_id, u64 slice,
			       u64 enq_flags) __ksym;
extern bool scx_bpf_dsq_move_to_local(u64 dsq_id) __ksym;
extern s32 scx_bpf_create_dsq(u64 dsq_id, s32 node) __ksym;

/* 内核 6.18 的 tools/sched_ext/include/scx/ 里有同名的宏。这里只抄用到的一小部分，
 * 免得把整个 scx 头文件树搬进仓库。
 *   BPF_STRUCT_OPS        —— 程序放在 "struct_ops/<名字>" 段
 *   BPF_STRUCT_OPS_SLEEPABLE —— 可睡眠的（init）
 *   SCX_OPS_DEFINE        —— "struct_ops" 段。本机 libbpf 是 1.2.2，还不认
 *                            新版的 ".struct_ops.link"，所以用老写法；加载器
 *                            用 bpf_map__attach_struct_ops() 挂，退出时 link
 *                            销毁、自动切回默认调度器。
 */
#define BPF_STRUCT_OPS(name, args...) \
	SEC("struct_ops/" #name) BPF_PROG(name, ##args)
#define BPF_STRUCT_OPS_SLEEPABLE(name, args...) \
	SEC("struct_ops.s/" #name) BPF_PROG(name, ##args)
#define SCX_OPS_DEFINE(__name, ...) \
	SEC(".struct_ops")          \
	struct sched_ext_ops __name = { __VA_ARGS__, };

/* 和 internal/sched/enforcer.go 里的 Class 一致 */
enum {
	DSQ_CRIT = 0,	/* Critical：关键路径上的任务 */
	DSQ_NORM = 1,	/* Normal */
	DSQ_BG   = 2,	/* Background：等待中、被降级或低优先级 */
};

#define NS_PER_MS	1000000ULL
#define SLICE_CRIT	(5ULL * NS_PER_MS)	/* 关键任务时间片短，响应快 */
#define SLICE_NORM	(20ULL * NS_PER_MS)

char _license[] SEC("license") = "GPL";

/* 可调参数，加载器可以在 load 之前改。 */
const volatile __u64 slice_crit_ns = SLICE_CRIT;
const volatile __u64 slice_norm_ns = SLICE_NORM;
/* 每派发 bg_every 次至少照顾一次后台队列，防止饿死。0 表示关闭。 */
const volatile __u32 bg_every = 8;

/* cgroup inode 号 → 调度类别。key 是 u64，value 取上面的 DSQ_* 枚举。 */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 65536);
	__type(key, u64);
	__type(value, u32);
} cg_class SEC(".maps");

/* 统计：三类队列各自的入队次数，用户态可以读出来画图。 */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 3);
	__type(key, u32);
	__type(value, u64);
} nr_enq SEC(".maps");

/* 派发总次数，后台队列的节拍就是按它算的。 */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, u32);
	__type(value, u64);
} nr_dispatch SEC(".maps");

static __always_inline void stat_inc(void *map, u32 idx)
{
	u64 *v = bpf_map_lookup_elem(map, &idx);

	if (v)
		__sync_fetch_and_add(v, 1);
}

/*
 * 任务归哪一类：看它所在 cgroup 的 inode 号。读 cgroups 用 CO-RE，
 * 不依赖 struct task_struct 的具体偏移。
 */
static __always_inline u32 class_of(struct task_struct *p)
{
	u64 cgid = BPF_CORE_READ(p, cgroups, dfl_cgrp, kn, id);
	u32 *c = bpf_map_lookup_elem(&cg_class, &cgid);

	if (!c)
		return DSQ_NORM;	/* 不是 Agent 的进程按普通处理 */
	return *c > DSQ_BG ? DSQ_NORM : *c;
}

void BPF_STRUCT_OPS(ts_enqueue, struct task_struct *p, u64 enq_flags)
{
	u32 c = class_of(p);

	stat_inc(&nr_enq, c);
	scx_bpf_dsq_insert(p, c, c == DSQ_CRIT ? slice_crit_ns : slice_norm_ns,
			   enq_flags);
}

void BPF_STRUCT_OPS(ts_dispatch, s32 cpu, struct task_struct *prev)
{
	u32 key = 0;
	u64 *n = bpf_map_lookup_elem(&nr_dispatch, &key);
	u64 seq = n ? __sync_fetch_and_add(n, 1) : 0;

	/* 每 bg_every 次先照顾一次后台队列，防饿死 */
	if (bg_every && seq % bg_every == 0 &&
	    scx_bpf_dsq_move_to_local(DSQ_BG))
		return;
	if (scx_bpf_dsq_move_to_local(DSQ_CRIT))
		return;
	if (scx_bpf_dsq_move_to_local(DSQ_NORM))
		return;
	scx_bpf_dsq_move_to_local(DSQ_BG);
}

s32 BPF_STRUCT_OPS_SLEEPABLE(ts_init)
{
	s32 err;

	if ((err = scx_bpf_create_dsq(DSQ_CRIT, -1)))
		return err;
	if ((err = scx_bpf_create_dsq(DSQ_NORM, -1)))
		return err;
	return scx_bpf_create_dsq(DSQ_BG, -1);
}

void BPF_STRUCT_OPS(ts_exit, struct scx_exit_info *ei)
{
	/* 策略出错或被看门狗踢掉时，内核自动切回默认调度器。 */
}

SCX_OPS_DEFINE(tianshu_ops,
	       .enqueue		= (void *)ts_enqueue,
	       .dispatch	= (void *)ts_dispatch,
	       .init		= (void *)ts_init,
	       .exit		= (void *)ts_exit,
	       .name		= "tianshu");
