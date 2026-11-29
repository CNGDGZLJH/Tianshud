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

2026-11-21，本机 WSL2 实例 `TianShu-openEuler-2403SP3`，普通用户 `tianshu`。
用户空间为 openEuler 24.03 LTS SP3 x86_64，运行内核为 `6.18.33.2-microsoft-standard-WSL2`，可见 24 个逻辑 CPU。
镜像来自 [openEuler 官方 WSL 目录](https://repo.openeuler.org/openEuler-24.03-LTS-SP3/WSL/)，ZIP 的 SHA-256 与同目录校验文件一致。

在仓库根目录运行 `bash scripts/env-check.sh`，并对 LSM 结果单独复核：

| 项目 | 本机实测 |
| --- | --- |
| cgroup v2 | 可用，控制器为 `cpuset cpu io memory hugetlb pids rdma` |
| eBPF、BTF | 内核启用了 BPF 系统调用与 BTF，`/sys/kernel/btf/vmlinux` 可读 |
| LSM | `CONFIG_BPF_LSM=y`，实例内缺少 `/sys/kernel/security/lsm`，BPF LSM 启用状态待确认。体检脚本也据此报告 Landlock 缺失，但普通用户调用 `landlock_create_ruleset(NULL, 0, LANDLOCK_CREATE_RULESET_VERSION)` 返回 ABI 7 |
| sched_ext | 运行内核未配置 `CONFIG_SCHED_CLASS_EXT` |
| KVM、Firecracker | 实例内缺少 `/dev/kvm`，未安装 Firecracker，guest 启动待在有 KVM 的目标机验收 |
| 工具 | Go 1.27.4、Python 3.11.6、Git 2.43.0、SQLite 3.42.0、bubblewrap 0.8.0、golangci-lint 2.15.0。尚未安装 clang、bpftool |

开发副本位于 `~/tianshu`。在提交 `46378c7` 上启用真实沙箱测试后，`make check` 通过，
golangci-lint 报告 0 项，pytest 通过 9 项，策略与沙箱包的竞态检查通过。进入实例后可复验：

```bash
cd ~/tianshu
TIANSHU_TEST_BWRAP=1 make check
TIANSHU_TEST_BWRAP=1 go test -race -count=1 ./internal/policy ./internal/sandbox
```

### 11 月 23 日补验 M0 虚拟化

这台 Intel 主机启动 Ubuntu WSL 后，共享内核加载 `kvm_intel`，openEuler 随后可见
`/dev/kvm`。仅给本次普通用户进程附加设备组，实测 KVM API 12、成功创建 VM。
Firecracker v1.18.0 以 1 vCPU、128 MiB 内存和只读 ext4 启动 Linux 6.1.155，
guest 的 PID 1 通过串口输出了启动标识和计数。见[本机复验步骤](../internal/sandbox/README.md#firecracker-实机验收)。

## 实验室物理机

（待填：型号、CPU、内存、openEuler 版本、内核版本）

## 3090 上的 vLLM

（待填：vLLM 版本、模型、是否开前缀缓存、KV cache 容量、开发机怎么转发端口）
