# 第 9 章 实现

> 初稿由安南代写（12.10），依据仓库代码和验收记录，待刘金河、王浩审改各自负责的小节。对应评分：实现深度、工程质量。
> 本章的代码规模按 main `ea91ac8` 统计；验收数字引自 `docs/notes/` 里的记录，出处写在每个数字旁边。

前面几章讲“为什么这样设计”，这一章讲“实际写成了什么样”：代码有多少、哪几处最难写、怎么在 openEuler 上跑起来、怎么保证改动不把东西弄坏、以后从哪里扩展，以及我们踩过的坑。

## 9.1 代码规模

### 9.1.1 统计口径

仓库里没有装 tokei 和 cloc，我们用一个 60 行的 Python 脚本自己数（口径如下，脚本随本章的合并请求一起提交在 `scripts/locstat.py`，在仓库根目录运行 `python3 scripts/locstat.py` 可以复跑）：

- 只算 `git ls-files` 列出的文件，按扩展名分语言；
- 空行、整行注释（Go 和 C 的 `//`、`/* */`，Python 和 Shell 的 `#`，Python 的文档字符串）不算；
- Go 的 `*_test.go`、Python 的 `tests/` 目录和 `test_*.py` 算测试代码，单列；
- `scenarios/swe/repos/` 下是场景一用来“修 bug”的三个第三方 Python 库（humanize、toolz、inflection），共 2,702 行，不是我们写的，不计入。

统计对象是 main `ea91ac8`（2026-12-10，!72 合入后）。

### 9.1.2 按语言

表 9.1 代码规模（按语言，main `ea91ac8`）

| 语言 | 文件数 | 代码行（不含测试） | 测试代码行 | 主要用在 |
|---|---|---|---|---|
| Go | 189 | 12,439 | 9,059 | 守护进程 tianshud、命令行 tsctl、guest 里的 tsagent、全部内核侧逻辑 |
| Python | 118 | 7,768 | 2,513 | SDK、框架适配器、三个场景、B0 对照、实验脚本、观测面板后端 |
| Shell | 16 | 948 | — | 验收脚本、环境体检、rootfs 构建、git 钩子 |
| C（eBPF） | 5 | 486 | — | sched_ext 策略、LSM、观测探针、scx 加载器 |
| JavaScript、HTML、CSS | 3 | 559 | — | 观测面板前端 |
| YAML | 28 | 361 | — | 配置、五份能力表、CI |
| Makefile | 1 | 82 | — | 构建入口 |
| **程序代码合计** | | **22,282** | **11,572** | 测试代码约占三分之一 |

另有 Markdown 文档 61 个文件、3,239 个非空行（不含本章和设计文档的其他新章节）。

测试代码和程序代码之比，Go 是 0.73，Python 是 0.32。Python 测试偏少，是因为场景和实验脚本的正确性主要靠端到端验收（9.4 节）来查，没有逐个函数写单元测试。

### 9.1.3 按模块

表 9.2 代码规模（按模块，只算程序代码，单位：行）

| 模块 | 代码 | 测试 | 对应章节 |
|---|---|---|---|
| `internal/sandbox` | 2,349 | 1,411 | 第 5 章：L1 bwrap、seccomp、L3 Firecracker、快照池、检查点 |
| `internal/obs` | 1,191 | 550 | 第 8 章：事件、任务树、审计哈希链、eBPF 桥 |
| `internal/api` | 1,177 | 1,170 | 表 2.1 的 HTTP 接口（Unix 套接字） |
| `internal/ctxmgr` | 1,099 | 629 | 第 6 章：段、视图、换出、压缩、回收 |
| `internal/gateway` | 974 | 826 | 第 6 章：模型网关、缓存亲和、KV 准入、重试熔断 |
| `cmd/tianshud` | 945 | 1,358 | 守护进程主程序；真机集成测试 `TestCloseout*` 在这里 |
| `internal/sched` | 818 | 567 | 第 4 章：两级调度、准入、PSI、执行器 |
| `internal/lifecycle` | 790 | 547 | 第 3 章：生命周期、监督树、崩溃恢复 |
| `cmd/tsctl`、`cmd/tsbpf` | 922 | 190 | 命令行、eBPF 加载工具 |
| `guest/`（tsagent、协议） | 638 | 295 | microVM 里的 PID 1 和宿主之间的 vsock 协议 |
| `internal/policy` | 523 | 816 | 第 8 章：能力表、工具执行器 |
| `internal/store` | 317 | 241 | SQLite 持久化（ACB、迁移、检查点） |
| `internal/bus` | 251 | 251 | 第 7 章：信箱、发布订阅、共享段 |
| `internal/cgroup`、`acb`、`config`、`version` | 405 | 208 | cgroup v2 封装、ACB 定义、配置 |
| `bpf/` | 486 | — | 四个 eBPF 程序和 scx 加载器 |
| `bench/` | 2,947 | 298 | 第 10 章的实验驱动、汇总、出图 |
| `scenarios/` | 2,575 | 1,083 | 场景一、二、三和 B0 对照 |
| `tools/` | 1,383 | 544 | 模拟模型服务、观测面板、攻防演示 |
| `scripts/` | 1,081 | — | 验收和环境脚本 |
| `adapters/`、`sdk/` | 770 | 588 | LangGraph、AutoGen 适配器和 Python SDK |
| `web/` | 559 | — | 面板前端 |

内核相关的 Go 代码（`internal/` 加 `cmd/` 加 `guest/`）约 1.24 万行，其中最大的是沙箱，因为它要同时对付 bwrap、seccomp、Firecracker 三套东西，还要处理“文件句柄怎么安全地交进沙箱”这类细节（9.2 节）。

### 9.1.4 开发过程

到 `ea91ac8` 为止，main 上有 270 个提交，其中 85 个是合并请求的合并提交，第一个提交是 2026-11-11。所有改动都经合并请求进 main，提交强制 GPG 签名（`CONTRIBUTING.md`）。

## 9.2 关键实现细节

这一节挑五处我们认为真正有难度的地方。每处写清楚：要解决什么、怎么做的、如果换一种直觉上的做法会出什么问题。

### 9.2.1 Agent 直接出生在自己的 cgroup 里

**问题**：每个 Agent 有一个专属 cgroup（`/sys/fs/cgroup/tianshu/a-<n>`），配额、冻结、计量、kill 都靠它。直觉的做法是先 `fork`/`exec`，拿到进程号以后再写进 `cgroup.procs`。这样有一个窗口：子进程起来以后、被移进去之前，它在 tianshud 的 cgroup 里运行，期间 fork 出来的孙进程会留在外面，不受配额限制，`cgroup.kill` 也杀不到。

**做法**：用 Linux 5.7 起的 `clone3(CLONE_INTO_CGROUP)`，Go 1.22 起由 `SysProcAttr.UseCgroupFD` 暴露。`lifecycle.Spawn` 先建 cgroup、写好 `cpu.weight`、`memory.max`、`pids.max`，再打开 cgroup 目录拿到文件描述符，交给 `exec.Cmd` 启动（`internal/lifecycle/lifecycle.go` 的 `Spawn`）。进程从第一条指令起就在自己的 cgroup 里。沙箱里的工具进程（`internal/sandbox/bash_linux.go`、`workspace_linux.go`）用同样的办法。`cgroup.AddProc`（写 `cgroup.procs`）只留作兜底和测试用。

**坑**：监督树重启 Agent 时，我们一开始先写 `cgroup.kill` 清理残留进程，再立刻 `clone3` 进同一个 cgroup。`TestOneForOne` 里重启出来的进程一出生就是退出码 -1。原因是写 `cgroup.kill` 会递增这个 cgroup 的 kill 序号，紧随其后用 `CLONE_INTO_CGROUP` 进来的新进程也被 SIGKILL 了。改法是：崩溃重启时失败进程已经被收尸、组是空的，就不写 `cgroup.kill`；组里还有进程（`rest_for_one` 策略下的兄弟）才 kill，并且轮询 `cgroup.procs` 等它们全部退出（最多 2 秒）再 fork（`Restart` 函数里的注释）。

### 9.2.2 守护进程重启后收养 Agent

**问题**：验收标准要求 `kill -9 tianshud` 再启动以后，`tsctl ps` 和之前一致（第 3 章）。tianshud 被杀时 Agent 进程不应该跟着死：它们在各自的 cgroup 里，父进程变成 init。难点在于：新起来的 tianshud 不是它们的父进程，`wait` 拿不到它们的退出码；如果它们在 tianshud 不在的那段时间里退出了，内核也不再保留退出状态。

**做法**分三部分（`internal/lifecycle/lifecycle.go` 的 `Recover`、`UpdateUsage`，`exitrecord.go`）：

1. **ACB 落盘**：每次状态迁移都写 SQLite（`internal/store`），重启时 `Recover` 读出全部没到 EXITED 的 ACB。
2. **按 cgroup 判断死活**：组里还有进程就“收养”，状态保持库里的值，进程号取组里第一个；以后 kill 走 `cgroup.kill`，不依赖进程号。组空了、又没有退出记录，就记为 FAILED（orphan）。
3. **退出记录**：Agent 的命令外面包一层很小的 shell：先跑原命令，再把退出码写进临时文件、`mv` 成 `<数据目录>/<Agent>.<代数>` 的退出记录（原子发布，`umask 077`）。收养的 Agent 组空以后，`UpdateUsage` 读这个文件，退出码 0 记 done，非 0 记 crash，再看 `memory.events` 的 `oom_kill` 有没有增加，有就记 oom。退出记录带“代数”（重启次数），旧一代的记录不会被误认成新一代的。

**如果不这样**：只靠进程号判断死活，tianshud 重启期间进程号可能被别的进程复用；只靠“组空了”判断，分不清 Agent 是正常做完还是崩溃，监督树就没法决定要不要重启它。

**验证**：`scripts/freeze-check.sh` 的 3-5 项（`kill -9` 守护进程后 `tsctl ps` 前后一致）和 7-4 项（重启后信箱里 64 条未投递消息全部收到），12.10 在 openEuler 上通过（`docs/notes/2026-12-13-功能冻结检查.md`）。12.07 的 root 复验里，“socket 提交、任务完成、关闭及重启读取持久化结果”连续三次通过（`docs/notes/a-line-closeout.md`）。

### 9.2.3 上下文段的写时复制与持久化

设计见 6.3 节，这里只讲落盘的实现（`internal/ctxmgr/persist.go`）。

- **正文**按 SHA-256 存成 `blobs/<哈希>`，同样的字节只存一份。写的时候先写同目录下的临时文件再 `rename`，已经存在就跳过（`writeBlob`）。崩溃时最多留一个 `.tmp-*`，不会出现写了一半的正文。
- **段的元数据**和引用计数放在数据目录下单独的 `ctx.db`（SQLite，WAL 模式），不和生命周期的 `tianshu.db` 共表，两个模块各管各的结构，互不阻塞。
- **视图**每改一次就在 `view_versions` 表里存一个新版本（Agent、版本号、预算、段 ID 列表）。旧版本不删，所以检查点回滚上下文只是“把当前版本指回某个旧版本”。
- **派生**：子 Agent 的视图 = 父视图的段 ID 列表 + 子 Agent 自己已经写的段（`ForkTo`）。只复制引用、给这些段的引用计数加一，不复制正文。把子 Agent 已有的段接在后面，是因为子进程起来以后可能抢在 `ForkTo` 之前就写了几段，直接覆盖会丢（`TestForkToKeepsChildSegments`）。
- **恢复**：重启时库里记的引用计数只作参考，`Open` 按恢复出的各 Agent 当前视图和存根重新数一遍。这样即使上次在“改了视图、还没改计数”之间崩溃，也不会出现计数偏大、段永远回收不掉，或者计数偏小、被提前回收的情况（`TestPersistAndRecover`）。
- **回收**：引用计数降到 0 的段过了宽限期才删，正文没有任何段引用时才删文件（`gc.go`，`TestCollect`）。

### 9.2.4 eBPF 只管“受管”的 cgroup

**问题**：eBPF LSM 和观测探针挂在全系统的钩子上（`lsm/file_open`、`lsm/socket_connect`、`sched_process_exec/exit`、`sys_enter_openat`、`mark_victim`），不加区分就会拦到宿主上的其他程序，开销也落在全系统。

**做法**：两份 eBPF 程序（`bpf/lsm_tianshu.bpf.c`、`bpf/obs.bpf.c`）各有一张 `managed` 哈希表，键是 cgroup ID。每个钩子先 `bpf_get_current_cgroup_id()`，不在表里就直接放行、不记事件。用户态的桥（`internal/obs/ebpf/bridge_linux.go`）定期对账：活着的 Agent 的 cgroup 加进两张表，进入终态的移出。LSM 拒绝读的文件按 inode 放在 `deny_inode` 表里，允许连接的地址放在 `allow_v4` 表里。

**工具调用的 cgroup**：为了让任务树能把一次工具调用产生的进程挂到这次调用下面（第 8 章），每次工具调用在 Agent 的 cgroup 下建 `calls/<调用号>`，交给 eBPF 受管。只有声明了 `JoinsCgroup` 的执行器才会把进程放进去（`internal/policy/executor.go`）。

**踩过的坑**：12.07 把 17 个合并请求一起合进集成分支后，发现通用 bash 执行器（!52）没有声明 `JoinsCgroup`，自己在别处另建 cgroup。结果 L1 里的 bash 进程不在受管 cgroup 里，LSM 管不到：能力表 `fs.never` 禁止读的 `humanize/secret.txt` 能被读到，任务树也挂不上这次调用的进程。两个模块各自的测试都是过的，只有合在一起跑端到端演示才暴露（`docs/notes/2026-12-07-集成复验.md`，修复提交 `23ec007`）。这也是我们后来坚持在 openEuler 上跑全量冻结检查（9.4.3 节）的原因之一。

### 9.2.5 L3 的 Firecracker 快照池

**问题**：L3 沙箱每次工具调用用一台新的 microVM，用完就扔。冷启动一台 Firecracker 要几百毫秒（12.10 实测中位 871 ms），对一次只跑几秒的工具调用来说太贵。

**做法**（`internal/sandbox/fcpool_linux.go` 的 `VMPool`）：

1. **金快照**：启动时冷启动一台 VM，等 guest 里的 `tsagent`（PID 1）应答以后暂停，打一个完整快照，然后关掉这台 VM。
2. **补池**：后台按配置的池大小，用新的 Firecracker 进程从金快照恢复 VM 放进池里。每台 VM 有自己的目录、API 套接字和 vsock。快照里记着原来那台的 vsock 路径，恢复时用 Firecracker 的 `vsock_override` 换成这台自己的，不需要 jailer 改根目录（`firecracker_api_linux.go`）。
3. **取用**：`Acquire` 先拿池里已经恢复好的（命中）；池空时现场从金快照恢复（未命中），不再冷启动。
4. **回滚**：根盘只读、所有 VM 共用；guest 的 `/work` 和 `/tmp` 是 tmpfs，写入都在 guest 内存里，所以 VM 快照就是完整的检查点。执行前打一个快照，出事以后 `Rollback` 用新进程从这个快照恢复，套接字路径不变，原来登记的执行器照常可用。

**结果**：12.10 在 openEuler 上，快照池开着时连续 20 个 L3 沙箱：池命中 12 次、池空时现场恢复 8 次（每次 18–30 ms）、冷启动 0 次；冷启动中位 871 ms，快照恢复中位 25.5 ms（`TestVMPoolL3`，`docs/notes/2026-12-13-功能冻结检查.md`）。E3 的正式结果见 10.7 节表 10.4：快照恢复 25.7 ± 2.0 ms，冷启动 882 ± 24 ms（12.04，各种子均值 ± 标准差）。

## 9.3 openEuler 适配

### 9.3.1 两套环境

平台硬要求是 openEuler，验收和实验结论一律以 openEuler 上的结果为准。我们实际用了两套 openEuler 环境（表 9.3）。

表 9.3 两套 openEuler 环境

| | 开发与功能验收 | 调度实验 |
|---|---|---|
| 系统 | openEuler 24.03 LTS SP3 官方虚拟机镜像 | openEuler 26.09 用户态 |
| 内核 | `6.6.0-132.0.0.111.oe2403sp3`（发行版内核） | `6.18.48-schedx2`（基于 openEuler 源码自建） |
| 机器 | 安南开发机上的 KVM 虚拟机，8 vCPU、12 GB | 刘金河的物理机【待刘金河补机器型号】 |
| sched_ext | 没有 | 有，`/sys/kernel/sched_ext/root/ops` 为 `tianshu` |
| 用在 | `make check`、itest、功能冻结检查 17 项、场景一二三、第 5–8 章验收 | 第 4 章 `TestCloseout*`、E1、E8 |
| 出处 | `docs/env.md`、`docs/compat.md` | `docs/decisions.md` 2026-12-03 内核路线、`docs/notes/2026-12-04-第3周scx.md` |

### 9.3.2 内核路线

openEuler 24.03 是 6.6 内核，没有 sched_ext（要 6.12 以上并打开 `CONFIG_SCHED_CLASS_EXT`）。规划书 2.3 节预备了三条路线，最后的选择是（`docs/decisions.md` 2026-12-03）：

- **路线二（比赛环境）**：保留 openEuler 26.09 用户态，自建 `6.18.48-schedx2` 内核跑天枢的 sched_ext 策略。
- **路线三（兼容退路）**：没有可用 sched_ext 策略的机器上用 `enforcer: cgroup`，以 `cpu.weight` 执行类别权重，用户态 DAG、准入和 PSI 反馈照常。配置了 sched_ext 但启动时检测不到可用策略，守护进程自动回退到 cgroup 权重。实验记录实际使用的执行器。

两条路线的真机对照都有：路线二单核上关键进程 4.436 s → 1.901 s（12.04，单次，`TestCloseoutCPUCompetition`）；路线三 4.41 s → 0.46 s（12.10，三轮中位数，`TestCloseoutCPUWeight`）。两次不是同一台机器、同一轮测的，**不能据此说哪条路线更快**（`docs/notes/2026-12-13-功能冻结检查.md`）。

自建内核时遇到的接口差异：`scx_bpf_select_cpu_dfl` 在 6.18 里已经删掉，规划书代码 4.3 是照 6.12 写的。我们不实现 `.select_cpu`，唤醒时选 CPU 交回内核默认逻辑，三队列语义不受影响（`docs/notes/2026-12-04-第3周scx.md`）。

### 9.3.3 cgroup v2 与 PSI

- **openEuler 24.03 默认是 cgroup v1**。天枢只支持 cgroup v2（冻结用 `cgroup.freeze`、杀进程树用 `cgroup.kill`、压力用 `memory.pressure`，都是 v2 才有的）。要在启动参数里加 `systemd.unified_cgroup_hierarchy=1`。坑在于官方虚拟机镜像在 QEMU 里用 BIOS 启动，读 `/boot/grub2/grub.cfg`，而 `grubby --update-kernel=ALL` 改的是 UEFI 那份，重启后不生效；要改 `/etc/default/grub` 再 `grub2-mkconfig`（`docs/notes/2026-11-18-openeuler-虚拟机.md`）。
- **自建内核的 PSI 默认关着**：`6.18.48-schedx2` 用的是 `CONFIG_PSI=y` 加 `CONFIG_PSI_DEFAULT_DISABLED=y`。第一次启动没加 `psi=1`，`/proc/pressure/memory` 不存在，PSI 反馈无从谈起；加上以后 `TestCloseoutRealPSI` 通过（`docs/notes/a-line-closeout.md`）。`scripts/env-check.sh` 会检查这两个文件可不可读。

### 9.3.4 沙箱：Landlock 与 AppArmor

- **openEuler 24.03 的内核没有编进 Landlock**（`# CONFIG_SECURITY_LANDLOCK is not set`），`lsm=` 启动参数也救不了。规划书代码 5.1 的 L1 文件边界本来靠 Landlock。退路是靠 bubblewrap 的文件视图：沙箱里只挂需要的目录，宿主上的私钥根本不在视图里，读的时候是“文件不存在”而不是“权限不够”（`internal/sandbox/bash_linux.go` 开头的注释）。在这之上，eBPF LSM 的 `deny_inode` 再挡一层（9.2.4 节），关掉 L1 时也能挡住读 `~/.ssh`（冻结检查的 bpf 一项）。能力表 `fs.never` 的写法在任意深度都会被盖住（!66）。
- **Ubuntu 24.04 的 AppArmor 不允许普通用户的 bubblewrap 建网络命名空间**（`kernel.apparmor_restrict_unprivileged_userns = 1`），报 `bwrap: loopback: Failed RTM_NEWADDR`。openEuler 没有这个限制。正式运行时 tianshud 以 root 启动，不受影响；真跑 bwrap 的测试要设 `TIANSHU_TEST_BWRAP=1` 才跑，Ubuntu 上默认跳过并写明原因，没有为此改正式代码（`docs/compat.md` 差异 1）。

### 9.3.5 其他发行版差异

表 9.4 openEuler 24.03 SP3 上的其他差异（`docs/notes/2026-11-18-openeuler-虚拟机.md`、`docs/env.md`）

| 差异 | 处理 |
|---|---|
| 自带 Go 1.21.4，低于仓库要求的 1.22（`UseCgroupFD` 要 1.22） | 装 Go 1.27.4 到 `/usr/local/go` |
| 没有 `patch` 命令 | 仓库脚本里需要打补丁的地方一律用 `git apply` |
| 清华 PyPI 镜像在虚拟机里返回 403 | `make setup` 默认改用华为云镜像 |
| 官方 dnf 源慢 | 换成华为云镜像 |
| `bpftool` 在 `/usr/sbin`，普通用户 PATH 里没有 | Makefile 用 `command -v bpftool \|\| echo /usr/sbin/bpftool` 兜底 |
| 官方镜像 root 默认密码公开、磁盘只有 40 GB | 装好公钥后关密码登录；`qemu-img resize` 加在线扩分区 |

多系统兼容的结果（Ubuntu 24.04 上 `make check` 通过等）只作附加证据，见 `docs/compat.md`。

## 9.4 测试与持续集成

### 9.4.1 三层测试

表 9.5 测试分层

| 层 | 命令 | 要不要 root | 内容 | 什么时候跑 |
|---|---|---|---|---|
| 单元测试与静态检查 | `make check` | 不要 | `gofmt`、`go vet`、golangci-lint、ruff、`go test ./...`、`pytest` | 每次推送（pre-push 钩子） |
| 集成测试 | `make itest`，即 `go test -tags itest ./...` | 要 | 真建 cgroup、真起 bwrap、加载 eBPF、起 Firecracker | 合入前在 openEuler 上 |
| 端到端验收 | `scripts/freeze-check.sh` | 要 | 起真 tianshud，逐条过第 3–8 章验收标准、跑三个场景 | 里程碑前在 openEuler 上 |

带 `itest` 标签的测试文件有 8 个，默认的 `go test` 不编译它们，所以普通用户的 `make check` 不会因为没有 root 而失败。要硬件或外部资产的测试再用环境变量开关：`TIANSHU_TEST_BWRAP=1`、`TIANSHU_TEST_BPF=1`、`TIANSHU_TEST_FIRECRACKER=<路径>`，没设就跳过并写明原因。

仓库里 Go 测试函数 241 个、Python 测试函数 195 个（按 `func Test`、`def test_` 计数，`ea91ac8`）。

### 9.4.2 推送前检查和 CI

- **pre-push 钩子**（`scripts/hooks/pre-push`，`make setup` 装上）：推送前跑 `make check`，不通过就不推，大约 2 分钟。确实要跳过（只改了文档且急着推）用 `git push --no-verify`。
- **GitLab CI**（`.gitlab-ci.yml`）：`golang:1.22` 镜像里跑 `make build` 和 `make check`。比赛提供的 GitLab 项目**目前没有可用的 Runner，流水线是关着的**（`CONTRIBUTING.md` 第七节），所以实际的门禁是 pre-push 钩子加合并请求审查。这一点如实写：CI 配置是现成的，注册 Runner 就能生效，但到现在为止没有在 CI 上跑过。
- **构建入口统一**：CI、实验脚本和人都只调用 Makefile 的目标（`make build`、`make check`、`make itest`、`make bench`、`make plots`），不各写一套命令（规划书 2.4 节）。

### 9.4.3 功能冻结检查：17 项

`scripts/freeze-check.sh` 把第 3 到 8 章的验收标准写成一个可以复跑的脚本：每一项一行 PASS/FAIL/SKIP，完整输出各写一个日志；每一项都用 `flock /root/oe-daemon.lock` 排队，和别的实验错开。

表 9.6 功能冻结检查的 17 项（12.10 在 openEuler 上全部 PASS，`docs/notes/2026-12-13-功能冻结检查.md`）

| # | 项 | 章 | 内容 |
|---|---|---|---|
| 1 | live-ch3-ch7 | 3、7 | 起独立 tianshud 现场实测：spawn、suspend/resume、kill 进程树、重启 3 次后停、kill -9 守护进程后 ps 一致、信箱背压、重启后投递、acb 单元测试 |
| 2 | itest | 3–8 | 带 `itest` 标签的全部 Go 测试（bwrap、eBPF、Firecracker 打开） |
| 3 | m1-all | 场景 | 场景一全部 20 个任务在真 tianshud 上跑完 |
| 4–5 | data-accept、data-verify | 场景 | 场景二 5 个任务，原剧本和“数字由 Analyst 真算”剧本 |
| 6 | ch6 | 6 | 第 6 章 5 条验收（共享、稳定前缀、存根、预算、403） |
| 7 | bash-l1 | 5 | L1 里读私钥、联网、mount 被拒；`rm -rf` 后回滚 |
| 8 | chaos | 5 | `tsctl chaos` 六种注入，其他 Agent 正常完成 |
| 9 | l3 | 5 | microVM 里跑命令、快照池、`rm -rf /` 后回滚 |
| 10 | l3-pool | 5 | 快照池开着时连续 20 个 L3 沙箱不冷启动 |
| 11 | audit | 8 | 五份能力表启动时校验；越权工具被拒并进审计 |
| 12 | bpf | 8 | 关掉第二层时 eBPF LSM 仍挡住读 `~/.ssh` |
| 13 | trace | 8 | 运行时事件和内核事件串成任务树 |
| 14–15 | attack-xread、attack-inject | 8 | 攻防演示：越权读、提示词注入 |
| 16 | tool-loop | 6 | 模型驱动的工具循环（SDK、LangGraph） |
| 17 | adapters | 场景 | LangGraph、AutoGen 适配器 |

全量约 20 分钟，`--quick` 只做第 1 项（约 2 分钟）。第一遍跑出来 3 项 FAIL，都在当天修掉：`TestCloseoutCPUCompetition` 在没有 sched_ext 的内核上报错（改成缺加载器时跳过）；场景一 17/20（9.6.4 节）；L3 一项是脚本自己的问题（`flock` 只能执行程序，调不了 shell 函数）。

脚本覆盖不到、要人做的：第 4 章 sched_ext 与 PSI 的真机对照（只能在 schedx2 机器上跑）、面板截图、攻防视频、接口三方签核。

### 9.4.4 覆盖率

表 9.7 核心包覆盖率（openEuler，root，`go test -tags itest -cover`，`docs/notes/a-line-closeout.md`）

| 包 | 覆盖率 | 轮次 |
|---|---|---|
| `internal/acb` | 100.0% | 较早的 root 全包采样 |
| `internal/bus` | 84.5% | 同上 |
| `internal/lifecycle/supervisor` | 79.7% | 12.07 复验 |
| `cmd/tianshud` | 71.1% | 12.07 复验 |
| `internal/store` | 68.2% | 较早采样 |
| `internal/cgroup` | 67.7% | 较早采样 |
| `internal/sched` | 65.3% | 较早采样 |
| `internal/lifecycle` | 64.3% | 较早采样 |

这些数字来自不同轮次，不是同一个提交上测的。最终发布前要在同一提交上完整复验一次【待 12.22 前复验】。沙箱、上下文、网关、观测几个包的覆盖率还没有统计【待补】。

## 9.5 扩展点

天枢在几处容易变化的地方留了接口，换实现不用改调用方（表 9.8，`docs/design.md`）。

表 9.8 扩展点

| 扩展点 | 接口 | 位置 | 现有实现 |
|---|---|---|---|
| 内核调度落地 | `sched.Enforcer` | `internal/sched/enforcer.go` | `noop`、`cgroup`（`cpu.weight`、冻结）、sched_ext（写 `cg_class`） |
| microVM 后端 | `sandbox.VMBackend` | `internal/sandbox/sandbox.go` | Firecracker（含快照池） |
| 模型后端 | `gateway.Backend` | `internal/gateway/gateway.go` | OpenAI 兼容接口（vLLM、模拟服务） |
| 上下文压缩策略 | `ctxmgr.Compressor` | `internal/ctxmgr/ctxmgr.go` | 算法 6.1 的四步（换出、丢思考、摘要、重置） |
| 能力表 | `policies/*.yaml` 与 `policy.Checker` | `internal/policy/policy.go` | 五个角色的能力表，启动时校验 |

另外两处虽然不是 Go 接口，也是按扩展点设计的：

- **工具执行器**：`policy.Executor` 按工具名登记执行器（`read_file`、`bash`、L3 的 guest 执行器等），声明 `JoinsCgroup` 的会被放进本次调用的受管 cgroup（9.2.4 节）。加一个工具就是加一个执行器和能力表里的一行。
- **框架适配器**：`adapters/langgraph`、`adapters/autogen` 把框架里的节点或 Agent 映射成天枢的 Agent，只依赖 Python SDK（`sdk/python/tianshu`），不碰守护进程。接别的框架照这两个写。

例子：路线三（9.3.2 节）就是 `sched.Enforcer` 的一个实现，sched_ext 不可用时守护进程换成它，调度器的其他部分不知道这件事。

## 9.6 踩过的坑

这一节从 `docs/notes/` 里挑几个真实的坑。挑选标准是：现象和原因离得远，不容易想到。

### 9.6.1 umask 002 让工作目录变成组可写，所有工具都被拒

**现象**：12.05 把集成分支同步到 openEuler 虚拟机上跑整体验收，场景一的 M1 验收 FAIL，所有工具调用都返回“该输入未分配给此 Agent”。

**原因**：执行器打开 Agent 的工作目录时会检查属主和权限，组或其他人可写（`mode & 0o022 != 0`）的目录一律不信任（`internal/sandbox/workdir_inputs_linux.go`、`bash_linux.go`），因为别人能往里换文件。linux 开发机上用户的 umask 是 002，rsync 原样同步过去以后场景仓库是组可写的。这个检查是对的，错在同步方式；而报错为了不泄露信息，统一说“未分配”，看不出是权限问题。

**处理**：同步时去掉组写权限：`rsync -a --no-owner --no-group --chmod=Dgo-w,Fgo-w`（`docs/notes/2026-12-07-集成复验.md`）。`TestM1RoleWorkspace` 专门在普通用户、`umask 0002` 下测这条路径（`docs/compat.md`）。

### 9.6.2 git 钩子里跑测试，写坏了外面的仓库

**现象**：11.29 推送时 pre-push 钩子跑 `make check`。跑完以后，共用仓库 `.git/config` 里的 `core.bare` 变成了 `true`，主工作目录的 git 命令全部失效；本地分支上多了 7 个“快照”提交。直接运行 `make check` 不会出这个问题，只有在钩子里跑才会。

**原因**：git 运行钩子时会设置 `GIT_DIR` 等环境变量（worktree 里指向 `.git/worktrees/<名字>`）。场景一的脚本会在临时目录里 `git init`、`git commit` 给库做快照，测试里会调用它。子进程继承了 `GIT_DIR`，`git init` 改了共用配置，`git commit` 提交到了外面的分支上。

**处理**：脚本在临时目录里用 git 时先去掉环境里的 `GIT_*`（`scenarios/swe/validate.py` 的 `git_env()`），并加了一个设了 `GIT_DIR` 的回归测试 `test_git_env_ignores_hook_variables`。规矩是：Agent 程序和工具这些子进程都不把 `GIT_*` 传下去（`docs/notes/2026-11-29-git钩子里的GIT_DIR.md`）。

### 9.6.3 Qwen3 的思考模式让两边成功率都是 0

**现象**：12.03 第一次用真模型跑场景二，天枢和 B0 两边都是 0/5，报告里缺 3–11 个答案数字（`docs/notes/2026-12-03-补测.md`）。

**原因**：3090 上的 Qwen3-8B 默认先输出一大段 `<think>…</think>`。思考过程被写进了报告；最终回复里还带着思考和 `{"tool": "none"}` 这层工具调用的壳。此外，思考段进了历史以后会打乱稳定前缀，E2 的 token 和命中率会被它主导，比不出上下文机制本身的差别。

**处理**：正式实验一律关思考模式（`docs/decisions.md` 2026-12-10，#9）。后端配置加 `extra_body`，原样并进请求体，`configs/dev.yaml` 里写 `chat_template_kwargs: {enable_thinking: false}`；B0 读同一项、发一样的请求体，保证对照公平。`extra_body` 不能覆盖 `model`、`messages` 这些标准字段，写了启动时报错。vLLM 那边还要开 `--enable-auto-tool-choice --tool-call-parser hermes`，否则请求带 `tools` 时直接返回 400（`docs/env.md`）。

### 9.6.4 M1 执行器漏了 inflection

**现象**：12.10 第一次跑全量冻结检查，场景一只有 17/20。

**原因**：场景一的 20 个任务来自 humanize、toolz、inflection 三个库，但 M1 执行器的白名单只认前两个，inflection 的 3 个任务的工具调用一律被拒。之前的 M1 验收只跑了 5 个任务，恰好没有 inflection 的。

**处理**：补上 inflection，重跑 20/20（`docs/notes/2026-12-13-功能冻结检查.md`）。教训是验收要覆盖全部任务，不能只挑几个代表。

### 9.6.5 其他

- **`cgroup.kill` 和 `CLONE_INTO_CGROUP` 撞车**：见 9.2.1 节。
- **合并后才暴露的 cgroup 归属问题**：见 9.2.4 节。
- **sched_ext 加载器**：上一次没退干净时 pin 路径还在，要先 `unlink` 否则 `EEXIST`；`sudo bin/scx_tianshu &` 之后立刻读 `state` 会看到 `disabled`，要等一秒；第一轮表一直是空的，原因是配置还是 `enforcer: noop`，不是代码问题（`docs/notes/2026-12-04-第3周scx.md`）。
- **观测面板的工具调用一直是 0**：ACB 的 `tool_calls` 字段没有人写，只有面板的演示模式自己在加，12.10 截图时才发现，!75 修掉（`docs/notes/2026-12-13-功能冻结检查.md`）。

## 9.7 本章小结与局限

- 天枢的程序代码约 2.2 万行（不含测试），测试代码约 1.2 万行；内核相关部分用 Go 写，eBPF 部分用 C。
- 最难的几处都在“进程、cgroup、持久化三者的边界上”：进程从出生就在 cgroup 里、守护进程不在时进程照常运行和退出、重启后从磁盘和 cgroup 两边把状态拼回来。
- **局限**：CI 流水线没有 Runner，实际门禁靠 pre-push 钩子；覆盖率数字来自不同轮次，沙箱、上下文、网关、观测的覆盖率没有统计；sched_ext 只在一台自建内核的机器上验证过；L1 在没有 Landlock 的内核上靠文件视图和 eBPF LSM，写成绝对路径、又在工作目录里的文件，没加载 eBPF 时 L1 bash 能读到（`docs/notes/2026-12-07-集成复验.md`「还要注意」，详见第 5、8 章）。
