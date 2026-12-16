# 第 9 章 实现

> 执笔：安南。对应评分：实现深度、工程质量。

前面几章讲「为什么这样设计」，这一章讲「实际写成了什么样」：代码有多少、哪几处最难写、怎么在 openEuler 上跑起来、怎么保证改动不把东西弄坏、以后从哪里扩展，以及踩过的坑。

## 9.1 代码规模

表 9.1 按语言统计 main `e94ce02`（2026-12-16）的代码：只算 `git ls-files` 列出的文件，空行和整行注释不算，测试代码单列，场景一用来「修 bug」的三个第三方库不计入（脚本 `scripts/locstat.py`，口径见 `docs/notes/2026-12-16-第9章明细.md`）。按模块的明细见附录 B 表 B.1。

**表 9.1 代码规模（按语言，main `e94ce02`）**

| 语言 | 文件数 | 代码行（不含测试） | 测试代码行 | 主要用在 |
|---|---|---|---|---|
| Go | 201 | 12,819 | 10,566 | tianshud、tsctl、guest 里的 tsagent、全部内核侧逻辑 |
| Python | 140 | 11,280 | 2,653 | SDK、框架适配器、三个场景、B0、实验脚本、排版和出图 |
| Shell | 16 | 976 | — | 验收脚本、环境体检、rootfs 构建、git 钩子 |
| C（eBPF） | 5 | 514 | — | sched_ext 策略、LSM、观测探针、scx 加载器 |
| JavaScript、HTML、CSS、YAML、Makefile | 33 | 1,031 | — | 观测面板前端、配置与能力表、构建入口 |
| **合计** | | **26,620** | **13,219** | 测试代码约占三分之一 |

Go 的测试与程序代码之比是 0.82，Python 是 0.24：场景和实验脚本的正确性主要靠端到端验收（9.4 节）来查。到 `e94ce02` 为止 main 上有 349 个提交，其中 115 个是合并请求的合并提交，第一个提交是 2026-11-11；所有改动都经合并请求进 main，提交强制 GPG 签名。

## 9.2 关键实现细节

挑五处真正有难度的地方，每处写清楚要解决什么、怎么做的、换一种直觉上的做法会出什么问题。

### 9.2.1 Agent 直接出生在自己的 cgroup 里

每个 Agent 有一个专属 cgroup（`/sys/fs/cgroup/tianshu/a-<n>`），配额、冻结、计量、kill 都靠它。直觉的做法是先 `fork`/`exec`、再把进程号写进 `cgroup.procs`，但这中间有一个窗口：子进程在 tianshud 的 cgroup 里运行，这时 fork 出来的孙进程留在外面，不受配额限制，`cgroup.kill` 也杀不到。我们用 Linux 5.7 起的 `clone3(CLONE_INTO_CGROUP)`（Go 的 `SysProcAttr.UseCgroupFD`）：`lifecycle.Spawn` 先建 cgroup、写好 `cpu.weight`、`memory.max`、`pids.max`，再把 cgroup 目录的文件描述符交给 `exec.Cmd`，进程从第一条指令起就在自己的 cgroup 里；沙箱里的工具进程用同样的办法。

坑：监督树重启时，先写 `cgroup.kill` 清理残留、再立刻 `clone3` 进同一个 cgroup，新进程一出生就被杀（`TestOneForOne` 里退出码 -1）。写 `cgroup.kill` 会递增这个 cgroup 的 kill 序号，紧随其后进来的进程也收到 SIGKILL。现在组已空时不写 `cgroup.kill`；组里还有兄弟进程才 kill，并轮询 `cgroup.procs` 等它们全部退出再 fork。

### 9.2.2 守护进程重启后收养 Agent

验收要求 `kill -9 tianshud` 再启动以后，`tsctl ps` 和之前一致。Agent 进程在各自的 cgroup 里，不会跟着 tianshud 死；难点是新的 tianshud 不是它们的父进程，`wait` 拿不到退出码，它们在 tianshud 不在时退出的话内核也不再保留退出状态。做法分三步（`internal/lifecycle` 的 `Recover`、`UpdateUsage`、`exitrecord.go`）：**ACB 落盘**，每次状态迁移都写 SQLite，重启时读出全部没到 EXITED 的 ACB；**按 cgroup 判断死活**，组里还有进程就收养，以后 kill 走 `cgroup.kill`，不依赖进程号；**退出记录**，Agent 的命令外面包一层很小的 shell，原命令结束后把退出码原子地写成 `<数据目录>/<Agent>.<代数>`，收养的 Agent 组空以后读它判断 done 或 crash，再看 `memory.events` 的 `oom_kill` 判断 oom，「代数」保证旧一代的记录不会被误认。**如果不这样**：只靠进程号，重启期间进程号可能被复用；只靠「组空了」，分不清正常做完还是崩溃，监督树没法决定要不要重启。冻结检查 3-5 项（`kill -9` 前后 `tsctl ps` 一致）和 7-4 项（重启后 64 条未投递消息全部收到）在 openEuler 上通过。

### 9.2.3 上下文段的写时复制与持久化

设计见第 6 章，落盘在 `internal/ctxmgr/persist.go`。正文按 SHA-256 存成 `blobs/<哈希>`，先写临时文件再 `rename`，同样的字节只存一份，崩溃时不会留下写了一半的正文。段的元数据和引用计数放在单独的 `ctx.db`（SQLite，WAL），和生命周期的库互不阻塞。视图每改一次存一个新版本，旧版本不删，所以回滚上下文只是把当前版本指回旧版本。派生时子 Agent 的视图是父视图的段 ID 列表加上子 Agent 自己已经写的段（`ForkTo`）：只给引用计数加一，不复制正文；接上子 Agent 已有的段，是因为子进程可能抢在 `ForkTo` 之前就写了几段，直接覆盖会丢。重启时库里的引用计数只作参考，按恢复出的视图重新数一遍，这样在「改了视图、还没改计数」之间崩溃也不会让段永远回收不掉或被提前回收（`TestPersistAndRecover`）。

### 9.2.4 eBPF 只管「受管」的 cgroup

eBPF LSM 和观测探针挂在全系统的钩子上（`lsm/file_open`、`lsm/socket_connect`、`sched_process_exec/exit`、`sys_enter_openat`、`mark_victim`），不加区分就会拦到宿主上的其他程序，开销也落在全系统。两份 eBPF 程序各有一张以 cgroup ID 为键的 `managed` 表，每个钩子先查 `bpf_get_current_cgroup_id()`，不在表里就直接放行；用户态的桥（`internal/obs/ebpf/bridge_linux.go`）定期对账，活着的 Agent 的 cgroup 加进表，进入终态的移出。每次工具调用在 Agent 的 cgroup 下建 `calls/<调用号>`，声明了 `JoinsCgroup` 的执行器把进程放进去，任务树才能把进程挂到这次调用下面（第 8 章）。

坑：12.07 把 17 个合并请求一起合进集成分支后，通用 bash 执行器没有声明 `JoinsCgroup`、自己另建 cgroup，L1 里的 bash 进程不受管，能力表 `fs.never` 禁止读的文件能被读到。两个模块各自的测试都是过的，只有合在一起跑端到端演示才暴露（`docs/notes/2026-12-07-集成复验.md`）。这是我们坚持在 openEuler 上跑全量冻结检查（9.4 节）的原因之一。

### 9.2.5 L3 的 Firecracker 快照池

冷启动一台 Firecracker 要近 900 ms，对一次只跑几秒的工具调用太贵。`VMPool`（`internal/sandbox/fcpool_linux.go`）启动时冷启动一台、等 guest 里的 `tsagent` 应答后打一个金快照；后台用新的 Firecracker 进程从金快照恢复 VM 补池，每台 VM 有自己的目录、API 套接字和 vsock，恢复时用 `vsock_override` 换成自己的 vsock 路径，不需要 jailer 改根目录；`Acquire` 先拿池里恢复好的，池空时现场恢复，不再冷启动。根盘只读、所有 VM 共用，guest 的 `/work` 和 `/tmp` 是 tmpfs，所以 VM 快照就是完整的检查点，出事后 `Rollback` 用新进程从执行前的快照恢复。启动延迟和内存见第 10 章 10.7 节（快照恢复 25.8 ms，冷启动 879 ms）。

## 9.3 openEuler 适配

平台硬要求是 openEuler，验收和实验结论一律以 openEuler 上的结果为准。我们用了两套 openEuler 环境（表 9.2）。

**表 9.2 两套 openEuler 环境**

| | 开发、功能验收与正式实验 | 调度实验 |
|---|---|---|
| 系统 | openEuler 24.03 LTS SP3 官方虚拟机镜像 | openEuler 26.09 用户态 |
| 内核 | `6.6.0-132.0.0.111.oe2403sp3`（发行版内核） | `6.18.48-schedx2`（按 openEuler 源码自建） |
| 机器 | KVM 虚拟机，8 vCPU、12 GiB，嵌套 KVM（宿主 i5-12400F） | 刘金河的物理机，i7-8550U、8 逻辑核、14.9 GiB |
| sched_ext | 没有 | 有，`/sys/kernel/sched_ext/root/ops` 为 `tianshu` |
| 用在 | `make check`、itest、冻结检查 17 项、第 5–8 章验收，E2–E7 | 第 4 章 `TestCloseout*`、E1、E8 |
| 出处 | `docs/env.md`、各实验的正式报告 | `docs/decisions.md` 2026-12-03、`docs/notes/w4-e1-e8.md` |

**内核路线。** openEuler 24.03 没有 sched_ext（要 6.12 以上并打开 `CONFIG_SCHED_CLASS_EXT`）。路线二：比赛环境用 openEuler 26.09 用户态加自建 `6.18.48-schedx2` 内核跑天枢的 sched_ext 策略；路线三：其他机器用 `cpu.weight` 执行类别权重，配置了 sched_ext 但检测不到策略时自动回退（第 4 章 4.7 节）。

**cgroup v2 与 PSI。** openEuler 24.03 默认是 cgroup v1，而天枢只支持 v2（`cgroup.freeze`、`cgroup.kill`、`memory.pressure`），要加启动参数 `systemd.unified_cgroup_hierarchy=1`。坑在于官方虚拟机镜像在 QEMU 里用 BIOS 启动，`grubby --update-kernel=ALL` 改的是 UEFI 那份 grub 配置，重启不生效，要改 `/etc/default/grub` 再 `grub2-mkconfig`（`docs/notes/2026-11-18-openeuler-虚拟机.md`）。自建内核的 PSI 默认关着（`CONFIG_PSI_DEFAULT_DISABLED=y`），要加 `psi=1`。`scripts/env-check.sh` 检查这两项。

**没有 Landlock。** openEuler 24.03 的内核没有编进 Landlock，规划书里 L1 的文件边界本来靠它。退路是 bubblewrap 的文件视图：沙箱里只挂需要的目录，宿主上的私钥根本不在视图里；在这之上 eBPF LSM 的 `deny_inode` 再挡一层，关掉 L1 时也能挡住读 `~/.ssh`。Ubuntu 24.04 的 AppArmor 不许普通用户的 bwrap 建网络命名空间，openEuler 没有这个限制；tianshud 以 root 运行不受影响，真跑 bwrap 的测试在 Ubuntu 上默认跳过并写明原因（`docs/compat.md`）。其余发行版差异（Go 版本太旧、没有 `patch`、镜像源、`bpftool` 不在 PATH 等）见附录 B 表 B.2；Ubuntu 上的兼容结果只作附加证据。

## 9.4 测试与持续集成

**表 9.3 测试分层**

| 层 | 命令 | root | 内容 | 什么时候跑 |
|---|---|---|---|---|
| 单元测试与静态检查 | `make check` | 不要 | `gofmt`、`go vet`、golangci-lint、ruff、`go test ./...`、`pytest` | 每次推送（pre-push 钩子，约 2 分钟） |
| 集成测试 | `make itest`（`go test -tags itest ./...`） | 要 | 真建 cgroup、真起 bwrap、加载 eBPF、起 Firecracker | 合入前在 openEuler 上 |
| 端到端验收 | `scripts/freeze-check.sh` | 要 | 起真 tianshud，逐条过第 3–8 章验收、跑三个场景 | 里程碑前在 openEuler 上 |

带 `itest` 标签的测试默认不编译，普通用户的 `make check` 不会因为没有 root 而失败；要硬件或外部资产的测试再用环境变量开关（`TIANSHU_TEST_BWRAP=1`、`TIANSHU_TEST_BPF=1`、`TIANSHU_TEST_FIRECRACKER=<路径>`），没设就跳过并写明原因。仓库里 Go 测试函数 267 个、Python 测试函数 208 个（`e94ce02`）。

**覆盖率。** 12.16 在 openEuler 24.03 虚拟机上以 root 对 main `e94ce02` 统一跑了一次 `go test -tags itest -cover ./...`（开 `TIANSHU_TEST_BWRAP=1`、`TIANSHU_TEST_BPF=1`，不配 Firecracker），结果见表 9.4。`internal/sandbox` 偏低，是因为 L3 的测试要 Firecracker 和 guest 镜像，这一轮跳过了（L3 在冻结检查和 E3 里另有实测）；`internal/obs/ebpf` 第一次因为没先 `make bpf` 失败，编译后单独补跑通过。

**表 9.4 Go 包的语句覆盖率（main `e94ce02`，openEuler，root，12.16）**

| 包 | 覆盖率 | 包 | 覆盖率 | 包 | 覆盖率 |
|---|---|---|---|---|---|
| `internal/acb` | 100.0% | `internal/obs` | 84.2% | `internal/sched` | 66.1% |
| `internal/gateway` | 92.4% | `internal/ctxmgr` | 83.8% | `cmd/tianshud` | 64.8% |
| `internal/policy` | 91.2% | `internal/lifecycle/supervisor` | 78.6% | `internal/cgroup` | 63.6% |
| `internal/bus` | 86.6% | `internal/lifecycle` | 71.0% | `internal/api` | 62.4% |
| `guest/protocol` | 86.2% | `internal/store` | 68.2% | `internal/sandbox` | 48.8% |
| `guest/tsagent` | 62.3% | `internal/obs/ebpf` | 38.6% | `cmd/tsctl` | 25.7% |

**功能冻结检查。** `scripts/freeze-check.sh` 把第 3 到 8 章能自动判的验收标准，加上场景一 20 个任务、场景二两套剧本、两个攻防演示和两个框架适配器，写成 17 项可复跑的检查，每项一行 PASS/FAIL/SKIP，全量约 20 分钟。12.10 在 openEuler 上 17 项全部通过（逐项见附录 B 表 B.3，`docs/notes/2026-12-13-功能冻结检查.md`），12.16 B 线补审时复跑，16 项通过，`trace` 一项暴露出一个由残留空 cgroup 触发的老缺陷（工具调用脱离 eBPF 第三层），修复后这一项复验通过（`docs/notes/2026-12-16-B线补审.md`）。sched_ext 与 PSI 的真机对照只能在 schedx2 机器上跑，不在脚本里。

**CI。** `.gitlab-ci.yml` 在 `golang:1.22` 镜像里跑 `make build` 和 `make check`，但比赛提供的 GitLab 项目没有可用的 Runner，流水线是关着的，实际的门禁是 pre-push 钩子加合并请求审查。CI、实验脚本和人都只调用 Makefile 的目标（`make build`、`check`、`itest`、`bench`、`plots`、`paper`），不各写一套命令。

## 9.5 扩展点

天枢在容易变化的地方留了接口，换实现不用改调用方（表 9.5）。路线三就是 `sched.Enforcer` 的一个实现，sched_ext 不可用时换成它，调度器的其他部分不知道这件事。

**表 9.5 扩展点**

| 扩展点 | 接口 | 现有实现 |
|---|---|---|
| 内核调度落地 | `sched.Enforcer`（`internal/sched/enforcer.go`） | `noop`、`cgroup`（`cpu.weight`、冻结）、sched_ext（写 `cg_class`） |
| microVM 后端 | `sandbox.VMBackend`（`internal/sandbox/sandbox.go`） | 接口已定义；Firecracker 快照池 `VMPool` 已接进 tianshud（第 5 章 5.3 节），但还是直接调用，没有改成经这个接口 |
| 模型后端 | `gateway.Backend`（`internal/gateway/gateway.go`） | OpenAI 兼容接口（DeepSeek、vLLM、模拟服务） |
| 上下文压缩策略 | `ctxmgr.Compressor`（`internal/ctxmgr/ctxmgr.go`） | 算法 6.1 的四步（换出、丢思考、摘要、重置） |
| 能力表 | `policies/*.yaml` 与 `policy.Checker` | 五个角色的能力表，启动时校验 |
| 工具执行器 | `policy.Executor`，按工具名登记 | `read_file`、`bash`、L3 的 guest 执行器等；加一个工具就是加一个执行器和能力表里的一行 |
| 框架适配器 | 只依赖 Python SDK | `adapters/langgraph`、`adapters/autogen` |

## 9.6 踩过的坑

从 `docs/notes/` 里挑三个现象和原因离得最远的，其余的（M1 白名单漏了一个库、sched_ext 加载器、面板计数）见 `docs/notes/2026-12-16-第9章明细.md`。

**umask 002 让所有工具都被拒。** 12.05 把集成分支同步到 openEuler 上跑验收，所有工具调用都返回「该输入未分配给此 Agent」。执行器打开 Agent 的工作目录时，组或其他人可写的目录一律不信任（别人能往里换文件）；开发机的 umask 是 002，rsync 原样同步过去后场景仓库是组可写的。检查是对的，错在同步方式；报错为了不泄露信息统一说「未分配」，看不出是权限问题。同步改用 `rsync --chmod=Dgo-w,Fgo-w`，`TestM1RoleWorkspace` 专门在 `umask 0002` 下测这条路径。

**git 钩子里跑测试，写坏了外面的仓库。** 11.29 推送时 pre-push 钩子跑完 `make check`，共用仓库的 `core.bare` 变成了 `true`，本地分支上多了 7 个「快照」提交；直接运行 `make check` 不会出这个问题。原因是 git 运行钩子时设了 `GIT_DIR`，场景一的脚本在临时目录里 `git init`、`git commit` 给库做快照，子进程继承了 `GIT_DIR`，改到了外面的仓库。现在脚本在临时目录里用 git 时先去掉环境里的 `GIT_*`，并加了回归测试（`docs/notes/2026-11-29-git钩子里的GIT_DIR.md`）。

**Qwen3 的思考模式让两边成功率都是 0。** 12.03 第一次用真模型跑场景二，天枢和 B0 都是 0/5。Qwen3-8B 默认先输出一大段 `<think>…</think>`，思考过程被写进了报告，最终回复里还带着工具调用的壳；思考段进了历史还会打乱稳定前缀，E2 的 token 和命中率会被它主导。正式实验一律关思考模式（`docs/decisions.md` 2026-12-10）：后端配置加 `extra_body`，`chat_template_kwargs: {enable_thinking: false}`，B0 读同一项、发一样的请求体；vLLM 还要开 `--enable-auto-tool-choice --tool-call-parser hermes`，否则带 `tools` 的请求直接返回 400。

## 9.7 小结与局限

天枢的程序代码约 2.7 万行（不含测试），测试代码约 1.3 万行；内核相关部分用 Go 写，eBPF 部分用 C。最难的几处都在进程、cgroup、持久化三者的边界上：进程从出生就在 cgroup 里，守护进程不在时进程照常运行和退出，重启后从磁盘和 cgroup 两边把状态拼回来。

**局限**：CI 流水线没有 Runner，实际门禁靠 pre-push 钩子；sched_ext 只在一台自建内核的机器上验证过；L1 在没有 Landlock 的内核上靠文件视图和 eBPF LSM，写成绝对路径、又在工作目录里的文件，没加载 eBPF 时 L1 bash 能读到（详见第 5、8 章）；`VMBackend` 接口还没有实际经过它调用的实现。
