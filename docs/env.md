# 环境记录

每个人装好 openEuler 开发环境以后运行 `bash scripts/env-check.sh`，把输出贴到自己那一节（规划书 2.2 节）。性能实验用的物理机也记在这里。

## 安南

（待填）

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
