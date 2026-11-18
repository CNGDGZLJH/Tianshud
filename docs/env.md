# 环境记录

每个人装好 openEuler 开发环境以后运行 `bash scripts/env-check.sh`，把输出贴到自己那一节（规划书 2.2 节）。性能实验用的物理机也记在这里。

## 安南

**机器**：Ubuntu 24.04 主机（i5-12400F，6 核 12 线程，31 GB 内存），KVM 虚拟机（QEMU，`-cpu host`，嵌套虚拟化已开）。
**虚拟机**：openEuler 24.03 LTS SP3 官方虚拟机镜像，8 vCPU、12 GB 内存、120 GB 磁盘；启动 `~/vms/openeuler/start.sh`，登录 `ssh oe`。
**对镜像做过的改动**：GRUB 加 `systemd.unified_cgroup_hierarchy=1`（默认是 cgroup v1）；dnf 源换成华为云镜像；装了 git、make、gcc、clang、llvm、bpftool；Go 1.27.4 放在 `/usr/local/go`（发行版自带的是 1.21.4，低于仓库要求的 1.22）。
**结果**：`make setup && make check` 全部通过（2026-11-18）。

体检报告（`bash scripts/env-check.sh`，2026-11-18）：

```
== 系统
NAME="openEuler"
VERSION="24.03 (LTS-SP3)"
  内核 6.6.0-132.0.0.111.oe2403sp3.x86_64，架构 x86_64，CPU 8 核
== cgroup
  [通过] cgroup v2
  可用控制器：cpuset cpu io memory hugetlb pids rdma misc
== eBPF
  [通过] BPF 系统调用
  [通过] BTF（CO-RE 需要）
  [通过] /sys/kernel/btf/vmlinux
  [缺失] sched_ext（需要 6.12+ 内核且打开 CONFIG_SCHED_CLASS_EXT）
  [通过] BPF LSM 已编译
  启用的 LSM：lockdown,capability,yama,apparmor,bpf
  [通过] BPF LSM 已启用
  [缺失] Landlock 未启用
== 虚拟化
  [通过] /dev/kvm
  kvm_intel 嵌套虚拟化：Y
  （vsock 由 Firecracker 自己实现，这一项只供参考）
== 工具
  [通过] go: go version go1.27.4 linux/amd64
  [通过] python3: Python 3.11.6
  [通过] clang: clang version 17.0.6 ( 17.0.6-63.oe2403sp3)
  [通过] bpftool: bpftool v7.2.0
  [缺失] firecracker
  [通过] sqlite3: 3.42.0 2023-05-16 12:36:15 831d0fb2836b71c9bc51067c49fee4b8f18047814f2ff22d817d25195cf3alt1
  [通过] git: git version 2.43.0
```

结论：
- sched_ext 缺失：openEuler 24.03 是 6.6 内核，和规划书 2.3 节的预判一致，内核路线由刘金河定。
- **Landlock 缺失，而且开不了**：openEuler 的内核没有编进 Landlock（`# CONFIG_SECURITY_LANDLOCK is not set`），改启动参数也没用。影响王浩的 L1 沙箱（8.3 节第二层）。走路线二（自编 6.12 以上的内核）可以和 sched_ext 一起解决，否则按第 5、8 章的退路处理。
- firecracker 没装：王浩负责（第 5 章）。

## 刘金河

（待填）

## 王浩

（待填）

## 实验室物理机

（待填：型号、CPU、内存、openEuler 版本、内核版本）

## 3090 上的 vLLM

（待填：vLLM 版本、模型、是否开前缀缓存、KV cache 容量、开发机怎么转发端口）
