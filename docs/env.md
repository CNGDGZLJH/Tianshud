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

2026-11-29 安南实测。3090 只跑 vLLM，不跑 tianshud（规划书 2.1 节）。

| 项目 | 内容 |
| --- | --- |
| 机器 | annan-3090，8 张 RTX 3090（24 GB），多人共用，每张卡上常有别人的进程 |
| vLLM | 0.8.5.post1（V1 引擎），torch 2.6.0+cu124；用现成的 conda 环境 `/data4/annan/workspace/agent_recovery/envs/agrec`（属于另一个项目，只用不改，不往里装包） |
| 模型 | `/data4/annan/workspace/agent_recovery/models/Qwen3-8B-AWQ`（awq_marlin 内核），`--served-model-name qwen3-8b`；备选同目录的 `Qwen2.5-7B-Instruct-AWQ` |
| 前缀缓存 | 显式 `--enable-prefix-caching`，`/metrics` 的 `vllm:cache_config_info` 里 `enable_prefix_caching="True"`，块大小 16 |
| KV cache 容量 | 单卡、`--gpu-memory-utilization 0.6`、`--max-model-len 32768` 时，启动日志 `GPU KV cache size: 48,752 tokens`（32K 长的请求最多并发 1.49 个）；网关 KV 准入的 90% 线约 43,876 token（6.6 节） |
| 工具调用 | 默认加 `--enable-auto-tool-choice --tool-call-parser hermes`，否则请求带 `tools` 时返回 400；实测返回标准的 `tool_calls` |
| 监听 | 3090 上的 `127.0.0.1:18000`（`127.0.0.1:8000` 已被别人的 uvicorn 服务占用） |
| 启动耗时 | 第一次约 240 s（torch.compile），有编译缓存以后约 90 s |

### 起停

按需启动、用完就停，不长期占卡。脚本在 3090 上执行，从开发机把仓库里的脚本喂过去：

```bash
ssh annan-3090 'bash -s -- start'  < scripts/vllm-3090.sh   # 挑空闲显存最多的卡，等到就绪，打印 KV 容量
ssh annan-3090 'bash -s -- status' < scripts/vllm-3090.sh
ssh annan-3090 'bash -s -- stop'   < scripts/vllm-3090.sh
```

参数用环境变量覆盖（写在远端命令里，例如 `ssh annan-3090 'VLLM_GPU=4 bash -s -- start' < scripts/vllm-3090.sh`）：`VLLM_GPU`（默认 auto）、`VLLM_GPU_UTIL`（默认 auto，取 0.6 和“剩余显存的 85%”中较小的）、`VLLM_PORT`（18000）、`VLLM_MODEL`、`VLLM_NAME`、`VLLM_MAX_LEN`（32768）、`VLLM_TOOL_PARSER`（hermes，设为空则不开工具调用）、`VLLM_EXTRA`。日志和 pid 在 3090 的 `~/tianshu-vllm/`。

注意：这个 conda 环境整体搬过目录，`bin/vllm` 的 shebang 还指向旧路径，脚本用 `python -m vllm.entrypoints.cli.main serve` 启动。

Qwen3 默认先输出思考过程；不要思考时在请求里加 `"chat_template_kwargs": {"enable_thinking": false}`。

### 指标（6.8 节）

`bench/vllm_metrics.py` 抓 `/metrics`，汇总前缀缓存、抢占、首 token 延迟等；指标名以 0.8.5.post1 的实际输出为准（样本在 `bench/tests/data/vllm-0.8.5-metrics.txt`）：

| 指标 | 含义 |
| --- | --- |
| `vllm:gpu_prefix_cache_queries_total`、`vllm:gpu_prefix_cache_hits_total` | 前缀缓存查询、命中，**按 KV 块计，不是按 token**（一块 16 token） |
| `vllm:num_preemptions_total` | KV 不够时的抢占次数 |
| `vllm:gpu_cache_usage_perc` | KV cache 占用（0 到 1） |
| `vllm:time_to_first_token_seconds`、`vllm:request_prefill_time_seconds` | 首 token 延迟、预填充时间（直方图） |

```bash
python bench/vllm_metrics.py --url http://127.0.0.1:8000          # 汇总一次（--json 给实验脚本用）
python bench/vllm_metrics.py --url http://127.0.0.1:8000 probe    # 同一个长前缀请求发两次
```

验证结果（在 3090 本机对 `127.0.0.1:18000` 跑 `probe`）：

```
模型 qwen3-8b，同一个长前缀请求发两次：
  第 1 次：prompt 7860 token，前缀缓存查询 +491 块、命中 +0 块，耗时 2.1588s
  第 2 次：prompt 7860 token，前缀缓存查询 +491 块、命中 +491 块，耗时 0.0534s
```

24,261 token 的长前缀：第一次预填充 8.46 s，第二次全部命中，首 token 0.062 s。

### 开发机怎么访问（还没打通）

`configs/dev.yaml` 里 vLLM 后端是开发机的 `http://127.0.0.1:8000/v1`，要从开发机做 SSH 端口转发到 3090 的 `127.0.0.1:18000`。2026-11-29 从安南的 linux 电脑直连 3090（`annan@121.46.19.2`，端口 20834）检查：

- `known_hosts` 里 `[121.46.19.2]:20834` 的旧主机密钥对不上（3090 实际的 ED25519 指纹是 `SHA256:/E3sYxOPBpZ/j83mghgLJcR+alLUAKTp7GMUeIPp/L8`，与经 2080 读到的一致）；
- 换掉旧记录后，linux 电脑的 `~/.ssh/id_ed25519` 没有在 3090 上授权，`Permission denied (publickey,password)`。

由安南决定是否打通。打通的做法是：在 linux 电脑上 `ssh-keygen -R '[121.46.19.2]:20834'` 删掉旧记录，把 linux 电脑的公钥加进 3090 的 `~/.ssh/authorized_keys`，然后在开发机上：

```bash
ssh -N -L 8000:127.0.0.1:18000 -p 20834 annan@121.46.19.2   # 开着这个窗口，开发机的 127.0.0.1:8000 就是 3090 上的 vLLM
curl -s http://127.0.0.1:8000/v1/models
```

openEuler 虚拟机里的 tianshud 怎么接这条转发，等打通以后再实测确定。
