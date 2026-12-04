# bpf

eBPF 程序（C，libbpf、CO-RE）。调度策略 `sched_tianshu.bpf.c` 归刘金河（第 4 章），观测探针和 LSM 归王浩（第 8 章）。只能使用 `docs/kernel-helpers.txt` 里列出的辅助函数（sched_ext 的 kfunc 见下）。

## sched_tianshu（第 4 章，`make scx`）

| 文件 | 说明 |
| --- | --- |
| `sched_tianshu.bpf.c` | struct_ops 策略：三个 DSQ（关键/普通/后台），按 cgroup 类别入队 |
| `scx_tianshu.c` | 用户态加载器，产物 `bin/scx_tianshu` |
| `vmlinux.h` `*.bpf.o` `*.skel.h` | `make scx` 生成，不进仓库（见 `.gitignore`） |

```bash
make scx                       # 生成 vmlinux.h → 编 .o → 生成骨架 → 编加载器
sudo bin/scx_tianshu           # 挂上（需要 root）；Ctrl-C 退出并切回默认调度器
```

- 编译时要 `-D__TARGET_ARCH_x86`、`-I bpf`；`bpftool` 在 openEuler 上位于 `/usr/sbin`。
- 本机把 `cg_class` 钉在 `/sys/fs/bpf/tianshu/cg_class`，tianshud 的 `ScxEnforcer` 往里写「cgroup inode → 类别」。
- 6.18 的 `vmlinux.h` 不带 `scx_bpf_*` 原型，使用前要自己写 `extern ... __ksym;`（见 `sched_tianshu.bpf.c` 顶部）。`scx_bpf_select_cpu_dfl` 在 6.18 已删除。
- 设计说明与真机验证步骤见 `docs/notes/2026-12-04-第3周scx.md`。
