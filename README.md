# 天枢 TianShu

**让智能体成为操作系统的一等公民。**

天枢是面向多智能体的操作系统级执行时（Agent Runtime），参加 2026 全国大学生计算机系统能力大赛操作系统设计赛（功能挑战赛道）。它以守护进程 `tianshud` 的形式运行在 openEuler 上：向上给 Agent 提供类似系统调用的接口（创建、等待、调用模型、调用工具、收发消息），向下把这些请求落实到 cgroup v2、eBPF（sched_ext、LSM、跟踪点）和 KVM 等内核机制上。

> Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备。

> **2026 年 11 月 29 日，王浩负责的首版工具调用链通过验收。** 普通用户的 Python SDK 可经 Unix socket 读取分配给 Agent 的文件。Agent 收到的实时事件可与宿主的审计记录逐条核对。[首版验收记录](#王浩的首版验收)

## 架构

```
应用        Planner   Coder   Tester   Reviewer   Analyst
适配        Python SDK · LangGraph 适配 · AutoGen 适配 · 命令行 tsctl
tianshud   控制面：生命周期(ACB、监督树) · 调度器(DAG、准入) · 上下文管理器 · 通信总线
           执行面：沙箱管理(进程级、microVM) · 策略引擎 · 模型网关 · 观测
openEuler  cgroup v2 · sched_ext · eBPF LSM 与跟踪点 · bubblewrap 与 seccomp · KVM（Firecracker）
```

## 环境要求

- openEuler 24.03 LTS 系列（开发也可以在别的 Linux 上做，内核特性以 `scripts/env-check.sh` 的体检结果为准）
- Go 1.26.0 以上（见 `go.mod`）、Python 3.11 以上、make、git
- 内核特性（集成测试和实验需要）：cgroup v2、BTF、BPF LSM、KVM；sched_ext 可选（6.12+，见 `docs/decisions.md` 的内核路线，没有时自动用 `cpu.weight`）

## 五分钟上手

```bash
make setup     # 第一次：建 .venv、装开发依赖和 git 钩子、检查提交签名
make build     # 编译到 bin/
make test      # 单元测试（不需要 root）
make mock      # 在当前终端运行本地模拟模型服务

# 第二个终端，在仓库根目录启动守护进程（管理 cgroup 需要 root）
sudo ./bin/tianshud -config configs/dev.yaml

# 第三个终端，查看当前 Agent 列表
sudo curl --unix-socket /run/tianshu/tianshud.sock http://localhost/v1/agents
```

全部目标见 `make help`。在一台全新的 openEuler 上从零复现，见下一节。

## 从零复现（openEuler 24.03 LTS SP3）

下面的步骤在一台全新的 openEuler 24.03 LTS SP3 x86_64 上（物理机或 KVM 虚拟机均可，建议 8 核、12 GB 内存、60 GB 磁盘；要跑 L3 microVM 时虚拟机须打开嵌套虚拟化）从零到跑通全部验收，全程用 root。我们的正式数据就是在这样一台 KVM 虚拟机上出的（`docs/env.md`）。每一步后面写了预期结果，对不上时先看括号里的说明。

官方虚拟机镜像（`openEuler-24.03-LTS-SP3-x86_64.qcow2.xz`）的磁盘只有 40 GB，root 默认密码是公开的 `openEuler12#$`。用它时先在宿主上 `qemu-img resize disk.qcow2 80G`，进虚拟机后 `echo ", +" | sfdisk --no-reread -N 2 /dev/vda && partx -u /dev/vda && resize2fs /dev/vda2` 扩好根分区；装上 SSH 公钥后把 `/etc/ssh/sshd_config` 的 `PasswordAuthentication` 改成 `no`。

**1. 打开 cgroup v2**（openEuler 24.03 默认是 cgroup v1，天枢只支持 v2）

```bash
sed -i 's/^GRUB_CMDLINE_LINUX="/&systemd.unified_cgroup_hierarchy=1 /' /etc/default/grub
grub2-mkconfig -o /boot/grub2/grub.cfg      # UEFI 启动的机器改成 /boot/efi/EFI/openEuler/grub.cfg
reboot
stat -fc %T /sys/fs/cgroup                   # 预期：cgroup2fs
```

（官方虚拟机镜像在 QEMU 里是 BIOS 启动，读 `/boot/grub2/grub.cfg`；用 `grubby` 改的是 UEFI 那份，重启后不生效，见 `docs/notes/2026-11-18-openeuler-虚拟机.md`。）

**2. 装依赖**（版本以 openEuler 24.03 SP3 官方源为准；官方源慢时用第一行换成华为云镜像）

```bash
sed -i "s#https://repo.openeuler.org/#https://mirrors.huaweicloud.com/openeuler/#g" /etc/yum.repos.d/openEuler.repo   # 可选
dnf install -y git make gcc clang llvm bpftool libbpf-devel bubblewrap python3 python3-pip \
    sqlite elfutils-libelf-devel zlib-devel e2fsprogs tar google-noto-sans-cjk-sc-fonts
# tar：官方镜像里没有，解压 Go 要用；中文字体：make plots 出图用，没有时图里的中文是方框
# 发行版自带的 Go 是 1.21，低于 go.mod 要求的 1.26，另装一份
curl -LO https://golang.google.cn/dl/go1.27.4.linux-amd64.tar.gz
rm -rf /usr/local/go && tar -C /usr/local -xzf go1.27.4.linux-amd64.tar.gz
export PATH=/usr/local/go/bin:$HOME/go/bin:$PATH   # 写进 ~/.bashrc
```

**3. 取代码、体检、构建、单元测试**

```bash
git clone https://gitlab.eduxiji.net/T2026105589913088/project3328599-425389.git tianshu && cd tianshu && git checkout v1.0
bash scripts/env-check.sh    # 预期：cgroup v2、BTF、BPF LSM、/dev/kvm 通过；sched_ext、Landlock 缺失是正常的（6.6 内核）
make setup                   # 建 .venv、装 Python 依赖（默认华为云 PyPI 镜像）、装 golangci-lint（GOPROXY 默认 goproxy.cn）
make build                   # 预期：bin/ 下有 tianshud、tsctl、tsbpf、tsagent，eBPF 目标编进 bpf/build/
make check                   # 预期：gofmt、vet、ruff、golangci-lint、go test、pytest 全过
```

`make setup` 最后关于提交签名的提示只对开发者有意义，复现时可以忽略。

**4. 起来看一眼**

```bash
scripts/m1-accept.sh          # 场景一的 5 个任务在真 tianshud 上从头跑到尾（模拟模型服务 + M1 受限执行器），预期 5 个 PASS
make run                      # 另开终端：模拟模型服务 + tianshud（configs/dev.yaml）；再开一个终端 ./bin/tsctl ps 看 Agent
make web                      # 观测面板 http://127.0.0.1:8088/（DEMO=1 看演示数据）
```

**5. 准备 L3 microVM 的资产**（不跑 L3 可以跳过，验收里 L3 两项会记 SKIP）

```bash
A=/root/.local/share/tianshu; mkdir -p $A/firecracker-v1.18.0 && cd $A/firecracker-v1.18.0
curl -LO https://github.com/firecracker-microvm/firecracker/releases/download/v1.18.0/firecracker-v1.18.0-x86_64.tgz
curl -LO https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.15/x86_64/vmlinux-6.1.155
sha256sum firecracker-v1.18.0-x86_64.tgz vmlinux-6.1.155   # 和 internal/sandbox/README.md 里的两个值对一下
tar xzf firecracker-v1.18.0-x86_64.tgz && cd - && make rootfs && cp run/rootfs.ext4 $A/
```

**6. 跑全部功能验收**

```bash
scripts/freeze-check.sh     # 约 20 分钟；第 3 到 8 章的验收标准逐条过
cat /var/tmp/tianshu-freeze-*/summary.txt   # 预期：17 项 PASS（没有 L3 资产时 L3 两项 SKIP）
```

每一项的完整输出在同一目录的 `<项>.log`，各项的含义见 `docs/notes/2026-12-13-功能冻结检查.md`。

**7. 复现实验**

```bash
make bench QUICK=1          # 每个实验 1 个种子、2 个任务，先估时间
make bench EXP=E5           # 单跑一个实验；make bench 跑全部，结果在 results/<日期>/<实验>/，汇总和出图由 make plots 重做
```

E2 要真模型（我们用 vLLM 0.8.5 + Qwen3-8B-AWQ，配置见 `docs/env.md` 和 `bench/experiments/E2.yaml`），其余实验都用模拟模型服务。每个实验的正式数字、提交号和复跑命令在 `docs/notes/` 对应的正式报告里，设计文档第 10 章引用的就是这些报告。

**8. sched_ext（可选）**：天枢的 sched_ext 策略要 6.12 以上并打开 `CONFIG_SCHED_CLASS_EXT` 的内核（发行版内核没有）。我们在 openEuler 26.09 用户态加按 openEuler 源码自建的 `6.18.48-schedx2` 内核上验证（路线二，`docs/decisions.md` 2026-12-03）；在这样的内核上 `make scx`，`sudo bin/scx_tianshu` 加载，配置里写 `enforcer: sched_ext`。在发行版内核上 tianshud 自动用 `cpu.weight`（路线三），其余功能不受影响。

**9. 设计文档**：`make paper` 生成 `docs/paper/天枢设计文档.pdf`（要 `typst`）。

## 王浩的首版验收

2026 年 11 月 29 日在本机 openEuler 24.03 LTS SP3（WSL2，x86_64）复验。正式 `tianshud` 重启后从 SQLite 恢复已有的 `coder` Agent，并按启动参数为它分配一个只读输入。该 Agent 中的普通用户通过 SDK 成功读取文件，返回句柄与输入的 SHA-256 一致。`git_push` 返回 HTTP 403 并说明角色策略明确禁止，`bash` 在未配置 L3 执行器时返回 HTTP 503。三次调用的 SSE 事件逐条匹配磁盘审计。[SDK 与审计复验步骤](internal/sandbox/README.md)

| 负责目录 | 11 月 29 日的验收结果与范围 |
| --- | --- |
| `internal/sandbox/` | L1 在 bubblewrap 中读取宿主预分配的文件。独立的 Firecracker 用例通过冷启动、策略触发的执行前快照和跨 VMM 恢复，恢复后读回相同的 34 字节，guest 计数从 2 继续到 3。磁盘为只读，SDK 执行 L3 命令留待后续接入。[虚拟机复验步骤](internal/sandbox/README.md#firecracker-实机验收) |
| `internal/policy/` | 执行器按服务端 ACB 中的角色选择能力表，在工具执行前检查工具名、文件路径和所需隔离级别。已验收允许读取、显式拒绝和执行器未就绪三条路径。 |
| `policies/` | 首版交付 `coder` 能力表。默认读取走 L1，`git_push` 显式禁止，`bash` 要求 L3 和执行前快照。[角色配置](policies/coder.yaml) |
| `internal/obs/` | 每个 Agent 只能订阅自己的工具事件。实测 `read_file`、`git_push`、`bash` 分别记录为 `ok`、`denied`、`unavailable`，SSE 与 `tool-audit.jsonl` 的序号、时间和结论一致。 |
| `guest/tsagent/` | 在真实 microVM 中经 vsock 握手并读取分配的只读文件，在新 VMM 中恢复后重新握手成功。测试用例构建专用测试盘，通用 `make rootfs` 仍待实现。 |
| `bpf/`（共同负责） | 本次观测来自运行时审计。王浩负责的内核观测探针和 LSM 拦截留待后续里程碑，仓库目前仅有目录说明。[eBPF 分工](bpf/README.md) |
| `tools/`（共同负责） | 本地模拟模型通过前缀缓存和剧本轮换两项测试。快照暂停、保存、恢复失败及请求取消已有沙箱测试覆盖，独立故障注入工具留待后续里程碑。[故障用例](internal/sandbox/guest_snapshot_linux_test.go) |

在验收代码 `2ba51da` 上，`make build`、`make check` 均通过，golangci-lint 报告 0 项，pytest 通过 9 项。`internal/policy`、`internal/obs`、`internal/api` 的 Go 竞态检查通过。12 月的功能冻结条件见[项目检查清单](docs/checklists.md)。

## 目录

| 目录 | 内容 | 负责 |
|---|---|---|
| `cmd/tianshud`、`cmd/tsctl` | 守护进程、命令行 | 刘金河 |
| `internal/acb`、`lifecycle`、`sched`、`cgroup`、`bus`、`store`、`api`、`config` | ACB 与状态机、生命周期与监督树、调度、cgroup、通信、存储、HTTP 接口、配置 | 刘金河 |
| `internal/sandbox`、`policy`、`obs`、`guest/tsagent`、`policies/` | 沙箱与容错、策略与审计、观测、microVM 代理、能力表 | 王浩 |
| `internal/ctxmgr`、`gateway`、`sdk/python`、`adapters/`、`scenarios/`、`bench/`、`web/` | 上下文管理、模型网关、SDK、框架适配、场景、实验、观测面板 | 安南 |
| `bpf/` | eBPF 程序（调度、观测、LSM） | 刘金河、王浩 |
| `tools/` | 模拟模型服务、故障注入 | 安南、王浩 |
| `scripts/`、`configs/`、`docs/` | 体检与部署脚本、配置、文档 | 公共 |

参与开发请先读 [CONTRIBUTING.md](CONTRIBUTING.md)；用 AI 编码助手时它会先读 [AGENTS.md](AGENTS.md)。

## 团队

三人行必有死锁：安南、刘金河、王浩。指导教师：陈鹏飞。

## 许可证

[木兰宽松许可证，第 2 版（MulanPSL-2.0）](LICENSE)
