#!/usr/bin/env bash
# scripts/env-check.sh：第 0 周的环境体检（规划书代码 2.1），输出贴进 docs/env.md
ok()  { printf '  [通过] %s\n' "$*"; }
bad() { printf '  [缺失] %s\n' "$*"; }
cfg() { # 查内核配置项
  local f=/boot/config-$(uname -r)
  [[ -r $f ]] || f=/proc/config.gz
  if [[ $f == *.gz ]]; then zgrep -q "^$1=y" "$f"; else grep -q "^$1=y" "$f"; fi
}
echo "== 系统"
grep -E '^(NAME|VERSION)=' /etc/os-release
echo "  内核 $(uname -r)，架构 $(uname -m)，CPU $(nproc) 核"
echo "== cgroup"
[[ $(stat -fc %T /sys/fs/cgroup) == cgroup2fs ]] && ok "cgroup v2" || bad "cgroup v2（需要 systemd.unified_cgroup_hierarchy=1）"
echo "  可用控制器：$(cat /sys/fs/cgroup/cgroup.controllers)"
echo "== eBPF"
cfg CONFIG_BPF_SYSCALL && ok "BPF 系统调用" || bad "CONFIG_BPF_SYSCALL"
cfg CONFIG_DEBUG_INFO_BTF && ok "BTF（CO-RE 需要）" || bad "CONFIG_DEBUG_INFO_BTF"
[[ -r /sys/kernel/btf/vmlinux ]] && ok "/sys/kernel/btf/vmlinux" || bad "/sys/kernel/btf/vmlinux"
cfg CONFIG_SCHED_CLASS_EXT && ok "sched_ext" || bad "sched_ext（需要 6.12+ 内核且打开 CONFIG_SCHED_CLASS_EXT）"
[[ -d /sys/kernel/sched_ext ]] && echo "  sched_ext 状态：$(cat /sys/kernel/sched_ext/state 2>/dev/null)"
cfg CONFIG_BPF_LSM && ok "BPF LSM 已编译" || bad "CONFIG_BPF_LSM"
echo "  启用的 LSM：$(cat /sys/kernel/security/lsm 2>/dev/null)"
grep -q bpf /sys/kernel/security/lsm 2>/dev/null && ok "BPF LSM 已启用" || bad "BPF LSM 未启用（启动参数 lsm= 里加 bpf）"
grep -q landlock /sys/kernel/security/lsm 2>/dev/null && ok "Landlock 已启用" || bad "Landlock 未启用"
echo "== 虚拟化"
[[ -c /dev/kvm ]] && ok "/dev/kvm" || bad "/dev/kvm（虚拟机里要打开嵌套虚拟化）"
for m in kvm_intel kvm_amd; do
  [[ -r /sys/module/$m/parameters/nested ]] && echo "  $m 嵌套虚拟化：$(cat /sys/module/$m/parameters/nested)"
done
cfg CONFIG_VHOST_VSOCK && ok "vhost-vsock" || echo "  （vsock 由 Firecracker 自己实现，这一项只供参考）"
echo "== 工具"
for t in go python3 clang bpftool firecracker sqlite3 git; do
  if command -v $t >/dev/null; then
    if [[ $t == go ]]; then ok "$t: $(go version)"; else ok "$t: $($t --version 2>&1 | head -1)"; fi
  else
    bad "$t"
  fi
done
