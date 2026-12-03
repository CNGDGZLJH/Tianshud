#!/bin/bash
# scripts/kernel-helpers.sh：在目标机（openEuler）上生成 docs/kernel-helpers.txt。
# 用法：sudo scripts/kernel-helpers.sh > docs/kernel-helpers.txt
# bpftool 探测不了 tracing、lsm 两类程序（要先有挂接目标），这两类以加载时校验器为准，
# 文件末尾手工维护「本项目在这两类里用到并已实际加载通过的辅助函数」。
set -euo pipefail
probe=$(bpftool feature probe kernel 2>/dev/null)
echo "# 这台内核实际可用的 eBPF 辅助函数（bpftool feature probe kernel 的输出摘录）"
echo "# 内核 $(uname -r)（$(cat /etc/openEuler-release 2>/dev/null || echo 未知发行版)），$(bpftool version | head -1)，$(date +%F) 生成。"
echo "# AGENTS.md 规定：eBPF 程序只能用这里列出的辅助函数。换内核后重新运行 scripts/kernel-helpers.sh。"
for typ in tracepoint raw_tracepoint; do
    echo
    echo "## $typ"
    awk -v t="eBPF helpers supported for program type $typ:" '$0==t{p=1;next} /^eBPF helpers supported/{p=0} p' <<<"$probe" | sed 's/^\t- //'
done
cat <<'TXT'

## tracing、lsm
# bpftool 对这两类输出「Could not determine which helpers are available」。
# 下面是 bpf/ 里的程序在这两类中用到、并在本机 `bpftool prog loadall` 实际加载通过（校验器接受）的辅助函数：
bpf_get_current_cgroup_id
bpf_get_current_pid_tgid
bpf_get_current_comm
bpf_ktime_get_ns
bpf_map_lookup_elem
bpf_probe_read_kernel
bpf_probe_read_kernel_str
bpf_ringbuf_reserve
bpf_ringbuf_submit
TXT
