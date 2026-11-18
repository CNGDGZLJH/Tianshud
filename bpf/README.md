# bpf

eBPF 程序（C，libbpf、CO-RE），用 bpf2go 生成 Go 加载代码。调度策略 sched_tianshu.bpf.c 归刘金河（第 4 章），观测探针和 LSM 归王浩（第 8 章）。只能使用 docs/kernel-helpers.txt 里列出的辅助函数。这里还没有程序时 make build 会跳过 eBPF。
