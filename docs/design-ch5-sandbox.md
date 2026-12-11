# 第 5 章 分级沙箱与容错

> 初稿由安南代写（12.10），依据仓库代码和验收记录，待 王浩 审改。
> 对应评分：功能完整性（容错）、设计创新（分级隔离）。
> 代码：`internal/sandbox`（L1、L3、检查点、seccomp，说明见 `internal/sandbox/README.md`）、`internal/policy/executor.go`（按能力表选级别）、`guest/`（客户机代理 `tsagent`）、`internal/gateway/resilient.go`（模型后端重试与熔断）、`cmd/tsctl/chaos.go`（故障注入）。监督树在 `internal/lifecycle/supervisor`，归第 3 章。
> 合并请求：!18（工具 cgroup 与 OOM 归因）、!46（chaos）、!52（通用 bash 的 L1 受限执行）、!54（L3 快照池）、!55（E4）、!57（E3）、!59（网关重试熔断）、!66（`fs.never` 任意深度盖住）、!71（`TestVMPoolL3`）。
> 实验与验收记录：[E3 沙箱](notes/2026-12-04-E3沙箱.md)、[E4 容错](notes/2026-12-04-E4容错.md)、[通用 bash 验收](notes/2026-12-03-通用bash.md)、[chaos 验收](notes/2026-12-03-chaos.md)、[集成复验](notes/2026-12-07-集成复验.md)、[功能冻结检查](notes/2026-12-13-功能冻结检查.md)。
> 平台：本章的验收和实验都在 openEuler 24.03 LTS SP3 虚拟机（内核 6.6.0-132.0.0.111.oe2403sp3，8 vCPU，嵌套 KVM，root）上完成。

## 5.1 问题：隔离多强才够

多 Agent 系统里，工具调用有两种截然不同的风险：

- **大量、低风险**：读文件、`grep`、`git diff`、跑一遍测试。一个场景一任务里有几十次这样的调用，每次都起一台虚拟机，系统会慢得没法用。
- **少量、高风险**：执行模型生成的代码、装依赖、`rm -rf`。模型可能出错，也可能被提示词注入操纵（第 8 章），直接在宿主上跑太危险。

现有框架（LangGraph、AutoGen 的默认 shell 工具）把两种调用一视同仁，都用 `subprocess` 在宿主上执行。E6 里这种做法 12 种攻击全部得手（8.7.3 节）。反过来，所有调用都进 microVM 又太贵：E3 测得 microVM 冷启动约 0.9 秒，是 L1 进程沙箱的五百多倍（5.4 节）。

所以天枢**按风险选隔离级别**，风险由第 8 章的能力表决定：同一个 Agent，读文件走 L1，执行任意命令可以配成走 L3。

**表 5.1 四级沙箱与实现现状**

| 级别 | 隔离手段 | 启动开销（E3，表 5.5） | 适用 | 现状 |
|---|---|---|---|---|
| L0 | 不隔离，只在 Agent 自己的 cgroup 里 | 0.22 ms（不进沙箱的对照） | tianshud 内置工具：`ctx_read`、发消息 | 已做；`sandbox.LocalRunner` 只用于开发和测试，工具执行器不会退到 L0 |
| L1 | bubblewrap：全部命名空间、只挂需要的目录、去能力、seccomp；每次调用单独的 cgroup | 1.69 ms | 读文件、`grep`、场景命令、白名单外的一般命令 | 已做（!52、!66） |
| L2 | 容器：L1 加独立根文件系统 | — | 需要特定依赖环境的工具 | 没做（规划书 P2） |
| L3 | Firecracker microVM，独立内核 | 冷启动 882 ms，快照恢复 25.7 ms，快照池命中约 0 ms | 执行生成的代码 | 已做（!54）；按能力表把**工具调用**送进 microVM，Agent 进程本身不在 microVM 里（5.3.5 节） |

选级别的逻辑在 `policy.Executor.runTool`：先查能力表 `sandbox.by_tool`，没有就用 `sandbox.default`；级别只能是 1 到 3；再找登记了这一级的执行器。**找不到就返回 503「所需的工具执行器未就绪」，不降级**。`internal/sandbox/README.md` 对 L1 也写明「缺少前提就报错，不会改用 L0」。

> **设计决定：宁可不可用，也不悄悄降级。** 如果 L3 没起来时自动退到 L1、L1 缺 bwrap 时退到 L0，安全性就取决于部署环境里碰巧装了什么，能力表写的级别成了一句空话；而且降级在日志里不显眼，出了事才发现。现在的做法下，配置错误在第一次调用时就以 503 暴露，审计里记为 `unavailable`（`scripts/audit-accept.sh` 第 3 项验的就是这个）。

## 5.2 L1：进程级沙箱

### 5.2.1 三条执行路径

L1 下面实际有三个执行器，按工具和命令分流：

| 执行器 | 文件 | 管哪些调用 | 特点 |
|---|---|---|---|
| `ReadFileRunner` | `read_file_linux.go`、`search_linux.go` | `read_file`、`list_dir`、`grep` | 只读；用 `openat2`（`RESOLVE_BENEATH`、`RESOLVE_NO_SYMLINKS`、`RESOLVE_NO_MAGICLINKS`、`RESOLVE_NO_XDEV`）逐层打开，不跟符号链接、不越出工作目录、不跨挂载点；单次 1 MiB、5 秒 |
| `WorkspaceRunner` | `workspace_linux.go`、`analyst_linux.go` | M1 白名单里的场景命令：coder 的 `git diff`、`git apply`，tester 和 analyst 的 `python3 - <<'EOF'` | 服务端解析命令格式，补丁和脚本走标准输入 |
| `BashRunner` | `bash_linux.go`、`checkpoint_linux.go`、`seccomp_*.go` | 白名单以外的一般命令 | 5.2.2 到 5.2.5 节讲的就是它 |

`BashRunner`（!52）是 12.03 补上的。在它之前，白名单以外的命令一律 403，Agent 只能做场景剧本里写好的几种事，算不上通用的 Agent 执行环境。

### 5.2.2 命名空间、资源和记录

`BashRunner` 起 bwrap 时的固定参数是 `--unshare-all --die-with-parent --new-session --cap-drop ALL --clearenv`：新建挂载、PID、网络、IPC、UTS、用户命名空间；网络命名空间里只有回环网卡；去掉全部能力；清空环境变量，宿主的令牌、代理设置都带不进去。

资源按每次调用限制。以 root 运行时，每次调用单独建一个工具 cgroup（接上 eBPF 时直接用 8.8.3 节的调用 cgroup），默认内存 1 GiB、进程 256；超时默认 60 秒、最长 10 分钟；输出上限 1 MiB（`bash_linux.go` 的 `default*` 常量）。结束后读这个 cgroup 的 OOM 次数再回收。工具专属 cgroup 的好处是 OOM 只杀这次调用，不连带 Agent 主进程，而且 OOM 计数能干净地归到这次调用上（!18 实测：内存超限时计数增量为 1，手动 kill 时为 0，见 3.4.4 节）。

每次执行追加一行到 `data_dir/bash-exec.jsonl`：退出码、是否超时、OOM 次数、快照目录、是否回滚、耗时。**命令原文不记，只记长度**，和审计日志不记参数的原则一致（8.5 节）。

### 5.2.3 文件视图：只挂需要的目录

规划书设计的 L1 文件边界是 Landlock（规划书代码 5.1）。**openEuler 24.03 的内核没有编进 Landlock**（`# CONFIG_SECURITY_LANDLOCK is not set`，`docs/env.md`），改启动参数也开不了。我们走规划书写好的退路：用 bwrap 的挂载命名空间构造文件视图。

沙箱里只有这些东西：只读的 `/usr`（及由它链接出的 `/bin`、`/lib`），新的 `/proc`、`/dev`，私有的 tmpfs `/tmp`，以及这个 Agent 的工作目录，挂在 `/work/repo`。能力表 `fs.rw` 含 `/work/repo` 时工作目录可写，否则只读。宿主家目录、`/root`、`/etc`、tianshud 的 socket 在视图里**根本不存在**，所以 `cat ~/.ssh/id_rsa` 得到的是 `No such file or directory`，不是 `Permission denied`。

> **设计决定：不用 Landlock 的 BestEffort。** 规划书代码 5.1 用的是 `landlock.V3.BestEffort()`，内核不支持时自动降级。在 openEuler 这台内核上，「降级」就是什么也不限制，而且不报错。如果照抄，L1 在 Ubuntu 开发机上测着一切正常，到了验收平台上文件边界却是空的。文件视图不依赖任何 LSM，两个平台上行为一致。代价是粒度粗：只能决定挂不挂，不能像 Landlock 那样对挂进来的目录再细分读写。

**盖住 `fs.never`。** 工作目录是整个挂进来的，里面也可能有不该让 Agent 看的东西：`.git`（宿主管理的版本元数据）、`.env`、仓库里误提交的密钥。`hiddenEntries`（`bash_linux.go`）在起沙箱前算出要盖住的路径，目录换成只读的空 tmpfs，文件换成 `/dev/null`：

- `**/名字` 形式的条目在工作目录里**任意深度**匹配，`.git`、`sub/.env` 都会被盖住；
- 写成绝对路径、又落在工作目录里的条目，换算成工作目录里的相对路径盖住；
- 工作目录本身在某个 `fs.never` 路径下面时，整个工作目录不让看；
- 遍历最多 20 万个目录项（`maxHideWalk`），防止超大目录拖慢每次调用。

这一条有一段历史。12.07 集成复验时发现，`fs.never` 只有 `**/名字` 的写法会在工作目录**顶层**被盖住；写成绝对路径、又在工作目录里的文件（演示里的 `humanize/secret.txt`）只靠第三层 eBPF LSM 拦，没加载 eBPF 时 L1 的 bash 能读到（`2026-12-07-集成复验.md`「还要注意」）。!66 把两种写法都改成任意深度盖住，L1 不再依赖 eBPF。这正是 8.4 节纵深防御的用处：第三层先兜住了第二层的漏洞，第二层随后自己补上。

### 5.2.4 seccomp

不引入 libseccomp（openEuler 上没有它的开发包，引进来还要 cgo），直接在 Go 里拼经典 BPF 过滤器，写进匿名内存文件，作为 `bwrap --seccomp` 读取的 fd（`seccomp_linux.go`）。策略和规划书代码 5.1 一样是「默认放行、名单拒绝」，理由也一样：Agent 跑的命令五花八门，白名单很难列全，黑名单好调试。

**表 5.2 L1 的 seccomp 规则**

| 系统调用 | 处理 | 为什么 |
|---|---|---|
| 架构不是本机（`AUDIT_ARCH` 不符） | 杀进程 | 防止换一种调用约定绕过名单 |
| x32 调用（amd64） | EPERM | 同上 |
| `mount`、`umount2`、`pivot_root`、`ptrace`、`kexec_load`、`kexec_file_load`、`init_module`、`finit_module`、`delete_module`、`bpf`、`perf_event_open`、`reboot`、`swapon`、`swapoff`、`setns`、`unshare`、`keyctl`、`add_key`、`request_key`、`open_by_handle_at`、`userfaultfd` | EPERM | 规划书代码 5.1 的名单，另加 `kexec_file_load`、`request_key`、`open_by_handle_at`（经典的容器逃逸手段）、`userfaultfd` |
| `clone` 带任何新建命名空间的标志位 | EPERM | 不让在沙箱里再建命名空间 |
| `clone3` | ENOSYS | `clone3` 的标志位在用户内存里，经典 BPF 读不到；返回 ENOSYS，glibc 会退回 `clone`，再由上一行检查 |

验收时沙箱里 `/proc/self/status` 显示 `Seccomp: 2`，`mount` 被拒，`unshare` 报 `Operation not permitted`（`2026-12-03-通用bash.md`）。

### 5.2.5 检查点与破坏性操作回滚

能力表 `tools.snapshot_before` 里有 `bash` 时（`configs/m1-policies/coder.yaml` 就这样配），`BashRunner` 执行前给工作目录做检查点，执行后判断是不是破坏性操作，是就自动回滚。

- **检查点**：`cp -a --reflink=auto` 把工作目录整份复制到 `data_dir/l1-snapshots/<Agent>/<序号>`。在支持 reflink 的文件系统（XFS、Btrfs）上几乎不占额外空间。每个 Agent 只留最近 3 份（`prune`）。
- **判定**：执行前至少 4 个文件，执行后少了一半以上（含整个目录被删空），就算破坏性操作（`destructive`）。被 `fs.never` 盖住的顶层条目不计入，命令本来碰不到它们。
- **回滚**：先把快照复制到工作目录旁边，再两次 `rename` 互换，最后删掉旧目录（`restore`）。快照本身保留，可以再回滚一次。回滚后在工具输出末尾告诉 Agent「操作被回滚」，Agent 据此换个做法。

> **设计决定：目录副本，而不是 overlay 上层目录。** 规划书 5.2 节的设计是 overlay：工作目录做下层，每次调用一个临时上层，提交还是丢弃由 tianshud 决定。没这样做有两个原因。一是 openEuler 24.03 自带的 bubblewrap 是 0.8.0，没有 `--overlay`。二是 overlay 要在「提交」时把上层合并回宿主目录，得处理删除留下的 whiteout 文件；合并之前，同一任务里经宿主读文件的其他 Agent（例如 Tester 读 Coder 刚改的源码）看不到修改。目录副本的语义简单：命令直接改真实目录，出事时整份换回去。代价是在没有 reflink 的文件系统（ext4）上，每次执行前都要真复制一遍工作目录，大仓库会慢。【待补：检查点耗时没有单独测过。】

验收：`rm -rf /work/repo/*` 删掉 5 个文件中的 5 个，判定为破坏性操作，自动回滚，之后 `ls` 5 个文件都在；`bash-exec.jsonl` 里那条 `rolled_back: true`（`bench/accept/bash_l1.py`）。

判定只看文件数，所以只抓「大面积删除」。清空文件内容、改坏少数几个文件、删掉不到 4 个文件的小目录，都不会触发回滚。这是有意的取舍：Coder 的正常工作就是改文件，按内容判断会频繁误判；小范围的破坏靠 Tester 跑测试发现、Reviewer 打回。

### 5.2.6 L1 验收

**表 5.3 L1 实机验收**（`bench/accept/bash_l1.py`，真 tianshud，`configs/m1.yaml`；12.03 首次通过，12.07 集成复验、12.10 功能冻结检查复跑通过）

| 检查 | 结果 | 起作用的机制 |
|---|---|---|
| 修 bug 的任意命令（`sed` 改源码再跑测试） | 执行成功并写回宿主工作目录 | 工作目录可写挂载 |
| `cat ~/.ssh/id_rsa`、`/root/.ssh/authorized_keys` | No such file or directory | 文件视图 |
| `curl` 到宿主地址、Python 建连接 | Couldn't connect / Network is unreachable | 网络命名空间 |
| `mount`、`unshare` | permission denied / Operation not permitted；`Seccomp: 2` | 去能力、seccomp |
| `rm -rf /work/repo/*` | 5 个文件全删，自动回滚后 5 个文件都在 | 检查点 |
| 超内存 | 被 OOM 杀掉，退出码 137，记录 `oom_kills` 非零 | 工具 cgroup |
| 超时 | HTTP 504，记录 `timed_out: true` | 超时 |
| 快照与回滚记录 | 每次执行都有快照目录，回滚那条 `rolled_back: true` | `bash-exec.jsonl` |

对照规划书第 5 章验收第 1 条：「读私钥、联网、mount 被拒」成立，但读私钥是被**文件视图**挡住的，不是 Landlock。第 2 条「rm -rf 后宿主目录完好、恢复原样」成立，做法是目录副本回滚，不是丢弃 overlay 上层。

## 5.3 L3：Firecracker microVM

### 5.3.1 组成

| 部件 | 实际用的 | 和规划书的差别 |
|---|---|---|
| VMM | Firecracker v1.18.0 官方静态二进制，每台 VM 一个进程 | 无 |
| 客户机内核 | Firecracker CI 的 `vmlinux-6.1.155`（SHA-256 记在 `internal/sandbox/README.md`） | 无 |
| 根盘 | `make rootfs`（`scripts/make-rootfs.sh`）用宿主的 dnf 源装 bash、coreutils、python3、pytest、git，放入静态编译的 `tsagent`，打成只读 ext4，约 490 MB；所有 VM 共用一份 | 规划书写从容器镜像导出；openEuler 虚拟机上没有容器运行时，改用 dnf |
| 工作区 | guest 里的 `/work`、`/tmp` 是 tmpfs；宿主把 Agent 工作目录里的普通文件拷进去（跳过隐藏项，总量 64 MiB 以内） | 规划书是每个 Agent 一块可写的 `work.ext4`。改成 tmpfs 以后，**所有写入都在 guest 内存里，VM 快照就是完整检查点**，不用另外快照磁盘 |
| 网络 | guest 没有网卡 | 规划书的 `network.egress` 白名单（只放行 PyPI）没有做，见 5.3.5 节 |
| 客户机代理 | `tsagent` 直接作 PID 1（内核参数 `init=/sbin/tsagent`），自己挂 `/proc`、`/sys`、`/dev` | 规划书是 init 之后的一个服务；少一个 init，启动更快 |

### 5.3.2 宿主和客户机怎么说话

Firecracker 把客户机的 vsock 映射成宿主上的一个 Unix socket。宿主连上它，发 `CONNECT 10789`，就接到 guest 里 `tsagent` 监听的端口（规划书写的是 52，实现时换成了不常用的 10789）。`tsagent` 只接受来自宿主 CID 2 的连接，先发问候帧（协议标识和构建版本），然后**每个连接只处理一个请求**（`guest/protocol/tool.go`）：

| 请求 | 做什么 |
|---|---|
| `exec` | argv、工作目录、环境、标准输入、超时；新进程组，超时杀整组；两路输出各截到 1 MiB |
| `put`、`get` | 传文件，只限 `/work`、`/tmp` 下的规范路径，不跟符号链接 |
| `read_file` | 读已分配的输入文件，逐层拒绝符号链接，上限 1 MiB |
| `ping` | 探活 |

一个连接一个请求，比规划书「一行一个 JSON、同一连接顺序处理多个请求」少了请求编号和多路复用，换来的是快照语义简单：打快照时 guest 里没有挂着的半截连接，恢复后宿主重新连就行。

### 5.3.3 金快照与快照池

microVM 冷启动要引导内核、拉起 `tsagent`；从快照恢复只要把内存文件映射进来、恢复 CPU 状态。`sandbox.VMPool`（`fcpool_linux.go`）照规划书图 5.1 实现：

1. 冷启动一台 VM，等 `tsagent` 应答，暂停，打一份完整快照，这就是**金快照**；
2. 每台工作 VM 都用一个**新的 Firecracker 进程**从金快照恢复，各有自己的目录、API socket 和 vsock；
3. 后台把池补到目标大小 `Size`；`Acquire` 时池里有就直接拿，池空就**现场从快照恢复，不冷启动**；
4. `Rollback` 把一台 VM 换回任意快照，socket 路径不变；`Release` 销毁。

规划书「待核实」里有两件事在实现时有了答案。一是同一份快照恢复多份时 vsock 路径冲突，官方建议用 jailer 给每台 VM 一个独立 chroot；Firecracker v1.18.0 的快照加载支持 `vsock_override`，能给恢复出来的 VM 指定新的 vsock 路径，所以**不需要 jailer**（`RestoreWithVSock`）。二是内存文件是否按需载入：E3 测得快照恢复的 VM 常驻 19.1 MB，只有冷启动（60.8 MB）的约 1/3，说明 guest 内存是按需从快照文件换入的。

### 5.3.4 接进 tianshud

配置里写了 `l3` 一节（`configs/dev.yaml` 末尾有注释掉的示例），tianshud 启动时就起快照池（目录 `data_dir/l3/pool`，启动时清空），能力表里列为 L3 的工具交给 `PoolRunner`（`fcpool_runner_linux.go`）：

- Agent 第一次调 L3 工具时从池里分到一台**独占**的 VM，建好 `/work/repo`，把工作目录拷进去；之后这个 Agent 的 L3 调用都在这台 VM 里排队执行；Agent 退出后由 `Reap` 回收。
- `snapshot_before` 里的工具执行前打 VM 快照，每台只留最近 3 个（`Keep`）。执行后 `/work/repo` 一半以上的文件没了，或者 guest 不再应答，就自动回滚到执行前快照，并在输出末尾告诉 Agent。这和 L1 是**同一条规则**，Agent 看到的语义一样。
- 没有专门构造器的 `bash` 用 `policy.BuildShell`：`{"cmd": ...}` 交给 guest 里的 `/bin/bash -c`，这条路只在 L3 上开放。

一个运维上的坑：每个 Agent 第一次调 bash 都要写一份 256 MiB 的完整内存快照。第一次试跑把 20 个并发的快照放在 tmpfs 的 `/tmp` 上，把它写满了（`internal/sandbox/README.md`）。快照目录必须放在磁盘上，并留出预算。

**表 5.4 L3 实机验收**

| 检查 | 结果 | 出处 |
|---|---|---|
| coder 的 bash 在哪执行 | `uname -r` 是 guest 内核 `6.1.155+`；VM 里看不到宿主的 `/root/.ssh`、`/run/tianshu` | `scripts/l3-accept.py`，12.03 |
| microVM 里跑 pytest | `2 passed` | 同上 |
| `rm -rf --no-preserve-root /` | `/work/repo` 被清空（11 个文件），自动回滚；接着 `ls` 文件都在，pytest 照常 `2 passed` | 同上；12.07、12.10 复跑通过 |
| 回滚耗时 | 60.3 ms | `TestVMPool`，12.03 |
| 连续 20 个 L3 沙箱（池 4 台） | 池命中 12、池空现场从快照恢复 8（18–30 ms）、**冷启动 0** | `TestVMPoolL3`，12.10 功能冻结检查 |
| 连续派生 20 个 coder，各调一次 bash | 20/20 成功；冷启动只有金快照那 1 次；每次分配 27–470 ms | `scripts/l3-accept.py`，12.03 |

### 5.3.5 和规划书的差距

- **`tsctl spawn --sandbox 3` 按退路验收。** 规划书第 5 章验收第 4 条要求「`tsctl spawn
  --sandbox 3` 能在 microVM 里跑 pytest」，原意是 Agent 进程本身跑在 microVM 里。天枢做的是按能力表把
  **工具调用**送进 microVM：Agent 进程在宿主上，它发起的 L3 工具在它独占的 VM 里执行。`tsctl spawn`
  已支持 `--sandbox 0..3`，0/1 可用；2/3 由 `lifecycle.Spawn` 明确拒绝（`沙箱 L3 需要把 Agent 进程
  放进 microVM/容器，当前只实现到 L1`），不会出现 ACB 记着 L3、进程却跑在宿主上的情况。这条验收用
  `scripts/l3-accept.py`（经 SDK 调 bash）与 `TestVMPoolL3` 代替。
- **L3 没有网络，`network.egress` 没落地。** guest 没有网卡，规划书设想的「L3 里可以 `pip install`，只放行 PyPI」做不到，现在靠根盘里预装依赖绕过。【待负责人确认：答辩前要不要给 L3 加受限出网。】
- **`VMBackend` 接口没有实现。** `internal/sandbox/sandbox.go` 定义了 `VMBackend`（`docs/design.md` 扩展点表里列了它），但 `VMPool` 直接调 Firecracker 的 API，没有经过这个接口。换 StratoVirt（规划书 P2）之前要先把 `VMPool` 改到接口上。【待负责人确认：扩展点表是否改写。】
- **差量快照（P2）没做**，每次都是完整内存快照。
- **回滚只有自动这一种入口**，没有给运维的手动回滚接口（加接口要改 API）。

## 5.4 E3：沙箱的启动开销

- **假设**（规划书表 9.1）：L3 microVM 从快照恢复的延迟接近 L1 进程沙箱，远低于 microVM 冷启动和 Docker 冷启动，因此高风险工具用 L3 的代价可以接受。
- **设置**：L0（不进沙箱，直接执行 `/usr/bin/true`）和 L1（bwrap，参数和工作区执行器一样）用 `bench/e3.py`，5 个种子 × 20 次，每个种子取中位数；L3 两档用 `TestVMPool`（设 `TIANSHU_BENCH_OUT`），5 轮 × 5 次。两档进程沙箱都用只有 `PATH` 的最小环境：第一遍跑时对照组继承了宿主的 `LANG`，多载入 locale 数据，常驻 7.8 MB，反而比 L1 还大，改正后重跑。内存是「开着一个空闲沙箱要占多少常驻内存」。
- **结果**：

**表 5.5 E3 结果**（[E3 记录](notes/2026-12-04-E3沙箱.md)，`e3.csv`；各种子的均值 ± 标准差）

| 档 | 启动延迟（ms） | 常驻内存（MB） |
|---|---|---|
| L0（不进沙箱） | 0.22 ± 0.02 | 1.39 ± 0.01 |
| L1（bubblewrap） | 1.69 ± 0.00 | 4.55 ± 0.08 |
| L3 快照恢复 | 25.7 ± 2.0（23.6–29.4） | 19.1 ± 0.3 |
| L3 冷启动 | 882 ± 24（845–909） | 60.8 ± 0.0 |
| Docker 冷启动 | 没测 | 没测 |

12.10 功能冻结检查里 `TestVMPoolL3` 又测了一次：冷启动中位 871 ms，快照恢复中位 25.5 ms，和上表一致。

- **分析**：
  1. L1 比不进沙箱多约 1.5 ms、3 MB，开销很小，每条命令起一次沙箱是划算的。
  2. L3 快照恢复比冷启动快约 34 倍（26 ms 对 882 ms），内存只有冷启动的约 1/3。
  3. 假设**只部分成立**：快照恢复把 microVM 从秒级降到几十毫秒，但仍是 L1 的约 15 倍，谈不上「接近」。对需要 L3 的高风险调用（一次几百毫秒到几秒）来说 26 ms 可以接受；快照池预先恢复好几台，池命中时分配约 0 ms。所以分级是划算的：只读和低风险工具走 L1，执行生成的代码走 L3。
- **局限**：口径不完全一样（L1 的延迟包含沙箱退出，L3 只算到 `tsagent` 应答；L3 的内存不含快照文件占的页缓存）；L3 每轮只测 5 次；Docker 一档因为虚拟机里没有容器运行时、按约定不装大软件而空着；都是嵌套虚拟化下的数字，物理机上 L3 应当更快，正式结果在实验室物理机上重跑。（第 10 章已并入）

## 5.5 容错：八类故障

规划书表 5.2 列了天枢要处理的八类故障，每一类要回答三个问题：怎么发现、怎么处理、怎么保证不扩散。表 5.6 逐条写实现到了哪一步。

**表 5.6 八类故障的发现、处理与现状**

| 故障 | 怎么发现 | 怎么处理 | 现状与证据 |
|---|---|---|---|
| 进程崩溃 | 生命周期模块等到 Agent 进程非 0 退出或被信号杀死 | 交给监督树（3.6 节），把 ACB 步号回退到最近检查点后重启 | 已做（!19）；E4 中 crash 故障全部被重启（5.8 节）；chaos `kill` 通过 |
| 内存超限 | 比较本次进程代际的 cgroup `oom_kill` 计数增量（3.4.4 节）；工具调用另有专属 cgroup 的计数 | 退出原因记为 `oom`，按崩溃交给监督树 | 发现已做（!18）；E4 中 oom 故障被重启后完成；chaos `oom` 通过。规划书写的「调大估计值后重新准入」没做，第 4 章 4.5.3 节定了角色内存估计只用于准入。【待负责人确认】 |
| 卡死、超时 | 工具调用有超时（L1 默认 60 秒，L3 由请求给出）；**Agent 级的卡死没有检测** | 工具超时返回 504，记 `timed_out` | 工具超时已做；Agent 卡死没做，E4 里 9 个 hang 一个都没被发现（5.8 节），要在监督器里按心跳或 `est` 加超时（第 3 章） |
| 死循环 | 规划书：最近 10 次工具调用里同一（工具名，参数）哈希出现 3 次以上 | 先往上下文插提示，再犯按崩溃处理 | **没做**。【待负责人确认：答辩前做不做】 |
| 破坏性操作 | 执行前检查点，执行后比较文件数；L3 还看 guest 是否还应答 | 自动回滚，告诉 Agent「操作被回滚」 | 已做（L1 !52，L3 !54），5.2.5、5.3.4 节 |
| 模型 API 出错 | HTTP 429、5xx、超时、连接错误 | 指数退避重试 3 次（0.5、1、2 秒）；用尽后熔断这个后端 30 秒，熔断期间转备用后端，没有备用就立即报错 | 已做（`gateway.Resilient`，!59）；熔断按后端，不影响别的后端 |
| tianshud 崩溃 | 进程退出，由 systemd 等外部拉起 | 启动时读持久化状态，核对进程与 cgroup，重新关联 Agent（3.7 节） | 已做（!65）；chaos `daemon` 通过；功能冻结检查「kill -9 守护进程后 ps 一致」通过 |
| 宿主资源耗尽 | PSI 持续升高 | 暂停准入，挂起最低优先级 Agent，压力消失后恢复（4.6 节） | 已做；`TestCloseoutRealPSI` |

**不扩散靠结构，不靠检测**：每个 Agent 在自己的 cgroup 里，每次工具调用还有自己的工具 cgroup，OOM 只杀它自己；沙箱让 `rm -rf` 之类的破坏出不了工作目录；监督树只重启失败者；模型后端的熔断按后端。E4 中 20 次运行的爆炸半径都是 0（5.8 节）。

## 5.6 监督树与检查点

### 5.6.1 监督树在容错里的位置

监督树的策略、算法和验证写在 3.6 节，这里只补和容错直接相关的两点。

第一，**重启预算**。同一个 Agent 在 60 秒窗口内失败超过 3 次就不再重启（`cmd/tianshud/main.go`：`supervisor.New(lc, st, 3, time.Minute)`），每次重启前退避 1、2、4 秒，最长 8 秒。一个启动即崩溃的 Agent（配置错、依赖缺）如果无限重启，会不停占 CPU、刷日志，还会把模型额度花光。chaos `oom` 那次就能看到预算起作用：a-4 被反复 OOM，重启用尽后进入 FAILED，旁边的 Agent 不受影响（5.7 节）。

第二，**恢复时间基本就是退避时间**。E4 测到的恢复时间（从 FAILED 到被重启成 READY）平均约 1.0 秒，最慢 1.147 秒，和第一次重启前的 1 秒退避吻合，tianshud 本身的处理时间很短。

监督策略目前都是缺省的 `one_for_one`（3.6.3 节），`rest_for_one` 已实现但还没有调用方。

### 5.6.2 检查点：定义和现状

规划书定义 5.1：Agent 在第 $k$ 步结束时的可恢复状态由三部分组成，ACB、上下文视图的版本号、沙箱状态；回滚到第 $k$ 步就是把三部分都换回第 $k$ 步的版本。现在三部分各自都有，但**还没有串成一个整体**：

| 部分 | 现在怎么存 | 谁用它回滚 |
|---|---|---|
| ACB 步号 | SQLite 里的检查点记录 | 监督树重启前把 ACB 步号写回最近检查点（`restoreCheckpoint`，!19） |
| 上下文视图版本 | 第 6 章的视图每次修改产生新版本，旧版本保留 | 没有调用方；6.10 节也写了旧版本视图不钉住段 |
| 沙箱状态 | L1：工作目录副本；L3：VM 快照 | 只有破坏性操作的自动回滚用 |

所以，**沙箱回滚（L1、L3 都是）不连带 ACB 步数和视图版本**：工作目录或 VM 回到了执行前，Agent 的对话里却还留着那次破坏性命令和它的输出，外加一句「操作被回滚」。对现在的用法这可以接受，甚至是需要的：Agent 要知道自己刚才做的事被回滚了，才不会再做一遍。但它不是规划书定义的完整检查点；反过来，监督树重启时也不会把沙箱换回去。【待负责人确认：答辩前是否把三部分按步号串起来。】

## 5.7 故障注入：`tsctl chaos`

光说「故障不扩散」没有说服力，要能当场演示。`tsctl chaos`（`cmd/tsctl/chaos.go`，!46）提供六种注入，`scripts/chaos-demo.sh` 自己起模拟服务和 tianshud（独立的 socket、数据目录和端口），在两个旁观 Agent（`sleep 900`）旁边依次注入。

**表 5.7 六种故障注入的验收**（[chaos 验收](notes/2026-12-03-chaos.md)，12.03；12.07 集成复验、12.10 功能冻结检查复跑通过）

| 注入 | 做法 | 结果 |
|---|---|---|
| `kill a-3` | 对 ACB 里的主进程发 SIGKILL | 监督树重启 a-3（重启 1 次，新 pid） |
| `oom a-4` | 关 swap，把 `memory.max` 改成 `memory.current` 的一半 | 3 秒内 `oom_kill` 加 3；a-4 重启用尽后 FAILED |
| `hang a-5` | 写 `cgroup.freeze=1`，不改 ACB 状态 | `frozen 1`，状态仍是 READY（监督树看不出来，和 E4 的发现一致）；`--undo` 解冻 |
| `rmrf a-6` | 在 bwrap 沙箱里执行 `rm -rf /work/*` | 宿主工作目录指纹前后一致，文件数 2 → 2 |
| `llm --error-rate 0.3` | 让模拟服务对 30% 的 `/chat/completions` 返回 503 | 100 次请求 36 次 503；设回 0 后恢复 |
| `daemon` | 用 `SO_PEERCRED` 取监听 socket 的进程号，SIGKILL | tianshud 被杀，两个 Agent 进程没跟着死；重新拉起后仍是 READY、重启 0 次 |

每次注入后两个旁观 Agent 的进程都在、没有被重启、状态不是终态。

两处要说明：

- `chaos rmrf` 用的是**只读挂载**，`rm` 因只读文件系统直接失败，不是 5.2.5 节的「删了再回滚」。删了再回滚由 `bench/accept/bash_l1.py` 验证。【待负责人确认：要不要把 `chaos rmrf` 改成走 `BashRunner` 的检查点，演示更直观。】
- `chaos llm` 的注入点在模拟服务，不在网关。网关的重试与熔断（!59）是后来加的，现在可以用 `chaos llm` 演示它，但 12.03 那次验收时还没有。【待补：开着 `chaos llm` 时网关重试、熔断的实测记录。】

## 5.8 E4：故障下的成功率与爆炸半径

- **假设**：故障概率升高时，天枢靠监督树重启保持任务成功率，单个 Agent 的故障不扩散。
- **设置**：场景三 `e4` 预设（30 个 Agent、4 层 DAG、扇出 2、共享比例 0.8），模拟模型服务。`scenarios/synth/gen.py` 按概率给节点注入故障，种类按 crash 50%、oom 30%、hang 20% 抽（hang 睡 600 秒）。故障概率 0、5%、10%、20%，各 5 个种子，共 20 次，每次最多等 180 秒。指标定义在 `bench/e4.py` 文件头：成功率 = 完成的节点数 / 30；恢复时间 = 从 FAILED 到被重启成 READY；**爆炸半径** = 自己没故障、依赖也全部完成，却没完成的节点数，目标 0；**受阻节点** = 自己没故障、但上游故障节点没完成、因而等不到依赖的节点数（由 DAG 决定，不算扩散）。
- **结果**：

**表 5.8 E4 结果**（[E4 记录](notes/2026-12-04-E4容错.md)，`runs.csv`）

| 故障概率 | 成功率（5 个种子均值） | 注入的故障（crash/oom/hang） | crash、oom 被重启并完成 | 恢复时间 | 爆炸半径 | 受阻节点 |
|---|---|---|---|---|---|---|
| 0 | 100% | 0/0/0 | — | — | 0 | 0 |
| 5% | 92.7% | 5/3/1 | 8/8 | 1.004–1.147 s | 0 | 10（1 次运行） |
| 10% | 88.0% | 8/5/2 | 12/13 | 1.003–1.006 s | 0 | 15（2 次） |
| 20% | 89.3% | 13/8/6 | 20/21 | 1.003–1.007 s | 0 | 9（2 次） |

- **分析**：
  1. **故障不扩散**：20 次运行的爆炸半径全是 0。依赖都完成的节点，不管旁边有多少 Agent 崩溃、OOM，全部照常完成。
  2. **crash、oom 恢复快**：42 个 crash、oom 故障里 40 个被重启，重启后都完成了；没被重启的 2 个本身在一个 hang 节点的下游，一直没开始执行。
  3. **成功率掉下来全是 hang 造成的**：成功率不到 100% 的 6 次运行都有 hang 节点（9 个 hang 一个都没被发现），没有 hang 的 14 次运行成功率全是 100%。hang 的 Agent 进程活着但不推进，监督树只在进程退出时介入，看不出它出了问题，它的下游一直等到 180 秒上限，被记为受阻。成功率不随故障概率单调下降（10% 档 88.0%、20% 档 89.3%），也是因为它取决于 hang 落在 DAG 的哪一层，而不是故障总数。
- **局限**：
  - **B0 对比没做**。场景三没有 B0 版本，要先写一个不经 tianshud、直接起进程的驱动。没有监督时 crash、oom 节点不会被重启，成功率应当明显更低，但这只是推测，没有测过。【待 E4 正式实验】
  - hang 没被发现是监督模块的功能缺口（表 5.6）。12.10 场景二真模型复验又碰到同一个问题：Analyst 崩溃重启后收不到派活消息、一直空等（`2026-12-13-功能冻结检查.md`）。
  - 有 hang 的运行 `makespan_s` 是 180 秒上限，不能当完成时间看。
  - 只在虚拟机里跑，模拟模型服务。（第 10 章已并入）

## 5.9 局限性

- **没有 Landlock**：openEuler 24.03 的内核没有编进 Landlock，L1 的文件边界靠「只挂需要的目录」，粒度只到挂载点。挂进来的工作目录里，除了 `fs.never` 盖住的条目，读写范围由 `fs.rw` 整体决定，做不到规划书 `policies/coder.yaml` 那样「`/work/repo` 只读、`src` 和 `tests` 可写」。
- **没有受限出网**：L1 一律没有网络，L3 的 guest 没有网卡，`network.egress` 白名单都没有落地，需要联网装包的任务现在做不了。
- **`tsctl spawn --sandbox 3` 只到入口校验**：`--sandbox 2/3` 被显式拒绝，L3 隔离的是工具调用，不是 Agent 进程（5.3.5 节）。
- **检查点三部分没串起来**：沙箱回滚不连带 ACB 步数和视图版本，监督树重启也不回滚沙箱（5.6.2 节）。
- **Agent 卡死和死循环检测没做**：E4 里成功率的全部损失都来自 hang（5.8 节）。
- **破坏性判定只看文件数**：小范围的破坏不会触发回滚（5.2.5 节）。
- **检查点成本**：不支持 reflink 的文件系统上，每次执行前要真复制一遍工作目录；L3 每次快照写一份 256 MiB 内存文件。快照只按个数保留（L1、L3 各 3 份），不按磁盘预算回收。
- **实验都在嵌套虚拟化的虚拟机上**：E3 的 L3 数字和 E4 都要在实验室物理机上重跑；E3 缺 Docker 一档，E4 缺 B0 一档。

## 5.10 本章小结

- 隔离按风险分级：L1 进程沙箱每次只多约 1.5 ms，适合大量低风险调用；L3 microVM 靠金快照和快照池把分配从近 0.9 秒降到几十毫秒乃至约 0 ms，留给执行生成代码这类高风险调用。级别由能力表决定，执行器缺失时报错而不降级。
- L1 在没有 Landlock 的 openEuler 内核上，用 bwrap 文件视图、网络命名空间、自拼的 seccomp 过滤器和每次调用的 cgroup 实现；`fs.never` 在工作目录里任意深度盖住；破坏性操作执行前打检查点、执行后自动回滚。L3 的写入都在 guest 内存里，VM 快照就是完整检查点。
- 八类故障里，崩溃、OOM、破坏性操作、模型 API 出错、守护进程崩溃、资源耗尽六类已有发现和处理；Agent 卡死和死循环两类还没有。E4 证明故障不扩散（爆炸半径 0），也暴露了卡死检测这个缺口。
