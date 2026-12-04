// SPDX-License-Identifier: GPL-2.0
/*
 * bpf/scx_tianshu.c：scx_tianshu 加载器（规划书 4.8 步骤 6）。
 *
 * 照内核 tools/sched_ext/scx_simple.c 的做法：
 *   1. 加载 sched_tianshu.bpf.c 编出来的 struct_ops 策略；
 *   2. 把 cg_class 表钉在 /sys/fs/bpf/tianshu/cg_class，tianshud 用 Go 的
 *      ScxEnforcer 往里写「cgroup inode → 调度类别」；
 *   3. 挂着不退出。Ctrl-C 或进程被杀时 link 一起销毁，内核自动切回默认调度器。
 *
 * 用法：sudo bin/scx_tianshu
 *       sudo bin/scx_tianshu --slice-crit-ms 3 --slice-norm-ms 20 --bg-every 8
 */
#include <errno.h>
#include <getopt.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include <bpf/libbpf.h>

#include "sched_tianshu.skel.h"

#define PIN_DIR		"/sys/fs/bpf/tianshu"
#define MAP_PIN		PIN_DIR "/cg_class"
#define ENQ_PIN		PIN_DIR "/nr_enq"
#define DISP_PIN	PIN_DIR "/nr_dispatch"
#define STATE_PATH	"/sys/kernel/sched_ext/state"
#define OPS_PATH	"/sys/kernel/sched_ext/root/ops"

static volatile sig_atomic_t stop;

static void on_signal(int sig)
{
	(void)sig;
	stop = 1;
}

static void usage(const char *prog)
{
	fprintf(stderr,
		"用法：%s [选项]\n"
		"  --slice-crit-ms N   关键任务时间片（毫秒，默认 5）\n"
		"  --slice-norm-ms N   普通/后台任务时间片（毫秒，默认 20）\n"
		"  --bg-every N        每派发 N 次照顾一次后台队列（0 关闭，默认 8）\n",
		prog);
}

/* 读一个 sysfs 小文件，去掉行尾换行；失败返回 NULL。 */
static const char *read_first_line(const char *path, char *buf, size_t n)
{
	FILE *f = fopen(path, "re");
	if (!f)
		return NULL;
	if (!fgets(buf, (int)n, f)) {
		fclose(f);
		return NULL;
	}
	fclose(f);
	buf[strcspn(buf, "\n")] = '\0';
	return buf;
}

static int parse_ms(const char *name, const char *arg, __u64 *out)
{
	char *end;
	unsigned long long v;

	errno = 0;
	v = strtoull(arg, &end, 10);
	if (errno || end == arg || *end || v == 0 || v > 1000) {
		fprintf(stderr, "%s 需要 1..1000 的整数，收到 %s\n", name, arg);
		return -1;
	}
	*out = v * 1000000ULL;
	return 0;
}

int main(int argc, char **argv)
{
	static const struct option opts[] = {
		{ "slice-crit-ms", required_argument, NULL, 'c' },
		{ "slice-norm-ms", required_argument, NULL, 'n' },
		{ "bg-every", required_argument, NULL, 'b' },
		{ "help", no_argument, NULL, 'h' },
		{ NULL, 0, NULL, 0 },
	};
	__u64 slice_crit = 0, slice_norm = 0;
	__u32 bg_every = 0;
	int bg_override = 0;
	struct sched_tianshu_bpf *skel = NULL;
	struct bpf_link *link = NULL;
	struct sigaction sa = { .sa_handler = on_signal };
	char state[64], ops[64];
	int err, opt;

	while ((opt = getopt_long(argc, argv, "c:n:b:h", opts, NULL)) != -1) {
		switch (opt) {
		case 'c':
			if (parse_ms("--slice-crit-ms", optarg, &slice_crit))
				return 2;
			break;
		case 'n':
			if (parse_ms("--slice-norm-ms", optarg, &slice_norm))
				return 2;
			break;
		case 'b':
			errno = 0;
			bg_every = (__u32)strtoul(optarg, NULL, 10);
			if (errno) {
				fprintf(stderr, "--bg-every 收到 %s\n", optarg);
				return 2;
			}
			bg_override = 1;
			break;
		default:
			usage(argv[0]);
			return opt == 'h' ? 0 : 2;
		}
	}

	sigaction(SIGINT, &sa, NULL);
	sigaction(SIGTERM, &sa, NULL);

	if (mkdir(PIN_DIR, 0755) && errno != EEXIST) {
		fprintf(stderr, "建 %s 失败：%s\n", PIN_DIR, strerror(errno));
		return 1;
	}

	skel = sched_tianshu_bpf__open();
	if (!skel) {
		fprintf(stderr, "打开策略失败（多为权限不够，需要 root）\n");
		return 1;
	}

	if (slice_crit)
		skel->rodata->slice_crit_ns = slice_crit;
	if (slice_norm)
		skel->rodata->slice_norm_ns = slice_norm;
	if (bg_override)
		skel->rodata->bg_every = bg_every;
	slice_crit = skel->rodata->slice_crit_ns;
	slice_norm = skel->rodata->slice_norm_ns;
	bg_every = skel->rodata->bg_every;

	/* 上一次没退干净会留下同名 map，先摘掉，免得 pin 报 EEXIST。 */
	unlink(MAP_PIN);
	unlink(ENQ_PIN);
	unlink(DISP_PIN);
	err = bpf_map__set_pin_path(skel->maps.cg_class, MAP_PIN);
	if (!err)
		err = bpf_map__set_pin_path(skel->maps.nr_enq, ENQ_PIN);
	if (!err)
		err = bpf_map__set_pin_path(skel->maps.nr_dispatch, DISP_PIN);
	if (err) {
		fprintf(stderr, "设置钉住路径失败：%s\n", strerror(-err));
		goto out;
	}

	err = sched_tianshu_bpf__load(skel);
	if (err) {
		fprintf(stderr, "加载 sched_ext 策略失败：%s\n", strerror(-err));
		goto out;
	}

	link = bpf_map__attach_struct_ops(skel->maps.tianshu_ops);
	if (!link) {
		err = -errno;
		fprintf(stderr,
			"挂载策略失败：%s（内核可能没开 CONFIG_SCHED_CLASS_EXT）\n",
			strerror(-err));
		goto out;
	}

	printf("scx_tianshu 已加载：slice_crit=%llums slice_norm=%llums bg_every=%u\n",
	       (unsigned long long)(slice_crit / 1000000ULL),
	       (unsigned long long)(slice_norm / 1000000ULL), bg_every);
	printf("  state=%s ops=%s\n",
	       read_first_line(STATE_PATH, state, sizeof(state)) ? state : "?",
	       read_first_line(OPS_PATH, ops, sizeof(ops)) ? ops : "?");
	printf("  cg_class 钉在 %s，Ctrl-C 退出并切回默认调度器\n", MAP_PIN);
	printf("  统计表：%s（三类入队次数）、%s（派发次数）\n", ENQ_PIN, DISP_PIN);
	fflush(stdout);

	while (!stop)
		sleep(1);

	printf("收到退出信号，摘掉策略\n");
	err = 0;
out:
	bpf_link__destroy(link);
	sched_tianshu_bpf__destroy(skel);
	return err ? 1 : 0;
}
