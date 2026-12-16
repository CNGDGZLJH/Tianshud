# 第 3 章 Agent 抽象与生命周期

> 初稿由安南代写（12.10），依据仓库代码和验收记录；刘金河 12.11 在 #13 里逐条确认，12.16 起 A 线由安南接管后定稿。
> 对应评分：设计创新（统一抽象）、功能完整性。对应赛题要求第二条：“设计统一的 Agent 执行抽象模型，明确其生命周期管理、状态转换及与操作系统资源之间的关系”。
> 代码：`internal/acb`（ACB 与状态机）、`internal/lifecycle`（生命周期）、`internal/lifecycle/supervisor`（监督树）、`internal/cgroup`（cgroup v2 封装）、`internal/store`（SQLite）、`cmd/tianshud/main.go`（组装与崩溃恢复）。
> 记录：`docs/notes/w2-runtime-verification.md`、`docs/notes/a-line-closeout.md`、`docs/notes/2026-12-13-功能冻结检查.md`；接口冻结见 `docs/decisions.md` 2026-12-03 条。
> 迁移的逐条说明、受控例外和内核缺陷的定位过程移到了 `docs/notes/2026-12-16-第3章明细.md`。

## 3.1 问题：框架里的 Agent 在内核眼里不存在

LangGraph、AutoGen 里的 Agent 是 Python 进程里的一个对象。操作系统只看得到这个 Python 进程，进程里有几个 Agent、谁在等模型、谁在跑 `pytest`、谁占了 3 GB 内存，内核一概不知道。由此带来三个问题：

| 问题 | 在框架里的样子 | 天枢的办法 |
|---|---|---|
| 故障不隔离 | 一个 Agent 死循环或内存泄漏，整个进程一起死，别的 Agent 陪葬 | 每个 Agent 是独立进程，住在自己的 cgroup 里（3.3 节） |
| 没法单独控制 | 想“暂停最耗资源的那个 Agent”，没有抓手 | 挂起、恢复、终止直接写这个 Agent 的 `cgroup.freeze`、`cgroup.kill` |
| 用量说不清 | 资源只能按进程统计，说不清是哪个 Agent 用掉的 | 每个 Agent 的 CPU、内存峰值、OOM 次数从它自己的 cgroup 读 |

天枢的做法是让 Agent 在内核里“有名有姓”：**进程**提供内核可调度的执行实体，**cgroup** 提供资源计量和控制的边界，**Agent 控制块（ACB）** 保存跨请求、跨守护进程重启都要用的逻辑身份。三者缺一不可。

- **只有进程、没有 ACB**：PID 会被复用，守护进程重启后仅凭一个数字认不出原来的 Agent；父子关系、任务归属、重启次数无处保存。
- **只有 ACB、没有 cgroup**：Agent fork 出的子进程（编译器、测试进程）逃出管理，挂起和终止会漏掉它们，内存也算不到 Agent 头上。
- **把 Agent 做成同一进程里的线程**：省掉了进程创建开销，但回到了框架的老问题，一个 Agent 的 OOM 会带走所有人。Agent 的节奏是秒级的模型调用，进程创建的毫秒级开销可以忽略（E7 测得 SDK 陷入 tianshud 一次约 94 μs，见 10.10 节）。

## 3.2 Agent 控制块

### 3.2.1 字段

ACB 相当于进程的 PCB（规划书定义 3.1，代码在 `internal/acb/acb.go`）。字段名就是接口里 JSON 的字段名，三条线都按它来。表 3.1 按用途分组列出全部字段。

**表 3.1 ACB 的字段**

| 分组 | 字段（JSON 名） | 作用 |
|---|---|---|
| 身份 | `id`、`parent`、`role`、`task_id` | `id` 形如 `a-<递增号>`，序号存在 SQLite 里，重启后接着编；`parent` 构成监督树；`task_id` 关联调度器的任务 |
| 状态 | `state`、`priority`、`created`、`updated` | `state` 只能经 `lifecycle.Transit` 修改（3.4 节） |
| 内核对象 | `cgroup`、`pid`、`sandbox`、`quota` | 见表 3.2 |
| 上下文与权限 | `ctx_view`、`policy`、`mailbox` | 关联第 6 章的视图、第 8 章的能力表、第 7 章的信箱 |
| 重启所需 | `cmdline`、`workdir` | 监督者重启和崩溃恢复要用原命令和工作目录重新起进程 |
| 统计与容错 | `usage`、`step`、`restarts`、`exit_code`、`exit_reason` | `usage` 含 token、模型调用、工具调用、CPU、内存峰值；`step` 是检查点步号；`exit_reason` 取 `done`、`killed`、`oom`、`timeout`、`crash` |

所有字段都持久化到 SQLite（`internal/store`，表 `acb`；状态迁移另记在只追加的表 `transitions` 里）。数据库开 WAL 模式和 5 秒忙等：读不挡写，HTTP 处理和每秒一次的采样同时写库时，后到的排队等待而不是报错。

### 3.2.2 设计决定：接口冻结后只加不改

ACB 是三条线共用的数据结构：调度器写 `priority` 和 `quota`，网关累加 `usage` 里的 token，沙箱写 `sandbox`，观测面板读全部字段。字段一旦改名，三个人的代码同时坏。所以 ACB 和表 2.1 的接口在 2026-12-03 一起冻结（`docs/decisions.md`「接口冻结基线」）：之后只允许增加可缺省的字段，修改既有约定要三位负责人共同确认。

冻结后加了两个字段，都是因为实现中发现规划书缺了东西：

- **`cmdline`**：监督者重启一个崩溃的 Agent、守护进程重启后收养 Agent，都需要知道“当初跑的是什么命令”。规划书的 ACB 里没有这一项，没有它就只能重启“空壳”。
- **`workdir`**：场景一里 Agent 不知道被修的库在哪，路径由 `POST /v1/tasks` 的 `workdir` 告诉 tianshud，子 Agent 继承父 Agent 的（`docs/decisions.md` 2026-11-29 场景一条）。重启时要回到同一个目录。

三方签核：刘金河 12.11、安南 12.16 签了「同意」；王浩没有回复，12.16 起 B 线由安南接管，接口按冻结基线不变（`docs/notes/2026-12-11-接口冻结签核.md`）。

### 3.2.3 两个保留字段的现状

`ctx_view` 和 `mailbox` 在冻结的接口里，但当前实现没有填写：上下文管理器和通信总线都直接以 Agent ID 为键找视图和信箱（`ctxmgr.ViewOf(id)`、`MemBus.mailbox(id)`），一个 Agent 只有一个视图、一个信箱，不需要额外的间接层。字段保留下来，是为以后一个 Agent 持有多个视图、或者几个 Agent 共用一个信箱留口子，当前不填。**不在 Spawn 时填成 Agent ID**：两个字段至今没有任何消费者，填进去等于给它们一个冻结前没人验证过的语义，以后想改还得改 ACB（12.11 刘金河确认）。

## 3.3 和内核对象的对应

表 3.2 是赛题要求的“与操作系统资源之间的关系”。规划书表 3.1 给出了设计，这里加一列“实现情况”，写明哪些照做、哪些改了、为什么。

**表 3.2 ACB 和内核对象的对应关系**

| ACB 字段或操作 | 对应的内核对象 | 谁来写 | 实现情况 |
|---|---|---|---|
| `cgroup` | `/sys/fs/cgroup/tianshu/a-<id>/`，Agent 和它的所有子进程都在里面 | 生命周期 | 照做 |
| `pid` | Agent 主进程；收养时取 `cgroup.procs` 里的第一个 | 生命周期 | 照做 |
| `quota.cpu_weight` | `cpu.weight`（1..10000，缺省 100） | 生命周期、调度器 | 照做；调度类别也经它折算（4.7 节） |
| `quota.mem_high`、`quota.mem_max` | `memory.high`、`memory.max` | 生命周期 | 照做；子 Agent 的 `mem_max` 不超过父 Agent 的 |
| `quota.pids_max` | `pids.max`，防 fork 炸弹 | 生命周期 | 照做 |
| `usage.cpu_usec` | `cpu.stat` 的 `usage_usec` | 每秒采样 | 照做 |
| `usage.mem_peak` | `memory.peak` | 每秒采样、退出时补读 | 照做 |
| OOM 判定 | `memory.events` 的 `oom_kill` | 退出监视、每秒采样 | 按进程代际比较增量（3.4.3 节） |
| 挂起、恢复 | `cgroup.freeze` 写 1 或 0，轮询 `cgroup.events` 的 `frozen` 确认生效 | 生命周期 | 照做；2 秒内不生效报错 |
| 终止 | `cgroup.kill` 写 1，一次杀掉整棵子树 | 生命周期 | 照做；文件不存在（5.14 以前的内核）时逐个 SIGKILL |
| 工具调用 | 每次调用一个专用 cgroup `tianshu/calls/<call>` | 沙箱管理 | 规划书是 `a-<id>/tc-<n>/`；实现不嵌在 Agent 的 cgroup 里，且只在 root 并接上 eBPF 时才建（`cmd/tianshud/trace.go`）。分开是为了让 eBPF 单独认领这次调用，Agent 的冻结和统计也只覆盖 Agent 自己 |
| `sandbox` | L1 是 bubblewrap 进程，L3 是 Firecracker 进程和它的 API socket | 沙箱管理 | 见第 5 章 |

几个实现上的决定：

- **进程出生就在 cgroup 里。** `Spawn` 打开 Agent 的 cgroup 目录，用 Go 1.22 的 `SysProcAttr.UseCgroupFD`（内核的 `clone3(CLONE_INTO_CGROUP)`）启动进程。**反例**：先启动进程再把 PID 写进 `cgroup.procs`（规划书的退路）会有一个窗口期，进程在 cgroup 外面；如果它在这个窗口里 fork，子进程就永远在 cgroup 外面，挂起和终止都会漏掉它。
- **控制器要在两层都打开。** 启动时在 `/sys/fs/cgroup` 和 `/sys/fs/cgroup/tianshu` 两级的 `cgroup.subtree_control` 都补上 `+cpu +memory +pids`。只开一层时，子组里的 `cpu.weight` 等接口文件被内核置成不可访问，打开时报 `EACCES`，看起来像文件权限问题，其实是控制器没开（`internal/cgroup/cgroup.go` 注释里记的实测教训）。
- **环境变量给 Agent 自己的 ID。** 进程环境里有 `TIANSHU_AGENT_ID`；socket 路径 `TIANSHU_SOCK` 由 `Spawn`、`Restart` 显式写成 tianshud 实际监听的路径，不再依赖守护进程自己的环境（!76），SDK 据此连接。
- **身份靠内核，不靠自报。** tianshud 在 Unix socket 上用 `SO_PEERCRED` 取调用方的 PID，再读 `/proc/<pid>/cgroup`。Agent 发来的请求必须同时满足：请求头 `X-Agent-Id` 等于路径里的 Agent，调用进程所在的 cgroup 等于这个 Agent 的 `cgroup`，并且 Agent 没有退出（`internal/api/tool.go` 的 `callerAgent`）。**反例**：只信请求里写的 Agent ID，一个被提示词注入控制的 Agent 就能冒充别人调工具、收别人的信。

## 3.4 状态机

### 3.4.1 八个状态和合法迁移

图 3.1 是 Agent 的状态机。和进程的五状态模型对照：READY 是就绪，THINKING 和 ACTING 合起来相当于运行，WAITING 是阻塞，EXITED 相当于僵尸态（ACB 保留，等父 Agent 回收）；多出来的 SUSPENDED 和 FAILED 分别对应挂起和故障。

```mermaid
stateDiagram-v2
    [*] --> NEW
    NEW --> READY: 准入、进程启动
    READY --> THINKING: 发模型请求
    THINKING --> ACTING: 工具调用
    ACTING --> THINKING: 工具返回
    THINKING --> WAITING: 阻塞收信
    READY --> WAITING: 阻塞收信
    WAITING --> READY: 消息到达
    THINKING --> READY
    READY --> SUSPENDED: 内存压力或用户
    WAITING --> SUSPENDED
    SUSPENDED --> READY: 恢复
    READY --> FAILED: 崩溃
    THINKING --> FAILED: 崩溃、OOM
    ACTING --> FAILED
    WAITING --> FAILED
    FAILED --> READY: 监督者重启
    FAILED --> EXITED: 重启预算耗尽
    THINKING --> EXITED: 正常退出
    READY --> EXITED
    WAITING --> EXITED
    SUSPENDED --> EXITED
    NEW --> EXITED
```

**图 3.1 Agent 的状态机（`internal/acb/acb.go` 的 `transitions`）。** THINKING 和 ACTING 交替就是 Agent 的推理与行动循环。

和规划书图 3.1 相比，实现多了两条边，都是实测逼出来的：

- **READY → FAILED**：进程还没发出第一次模型请求就崩溃，是第 1 周最常见的失败形态（命令写错、工具启动失败、`false`）。规划书没有这条边，退出监视想把 Agent 标成 FAILED 被状态机拒绝，集成测试卡死。
- **READY → WAITING**：Agent 启动后第一件事就是收信（场景一里 Coder、Tester、Reviewer 都是先等 Planner 派活），这时它还没进过 THINKING。

两条边都在 2026-12-03 的接口冻结基线里登记（`docs/decisions.md`）。

### 3.4.2 唯一的修改入口

所有状态修改都经过 `Transit(id, to, reason)`：先用 `CanTransit` 查表，再往 `transitions` 表追加一行（从哪个状态、到哪个状态、原因、时刻），再写 ACB，最后唤醒等在这个 Agent 上的 `Wait` 长轮询。不允许任何模块直接改 `state`；三处受控的例外（强制终止、守护进程重启后的 orphan、收养的 Agent）写在 `transitLocked` 里，逐条见明细。

**为什么这么严**：第 5 章的故障恢复和第 8 章的审计都假设“状态变化都有记录”。如果某个模块绕过 `Transit` 直接改状态，崩溃恢复时库里的状态和实际不符，审计链上也少一环。`GET /v1/agents/{id}/transitions` 能列出一个 Agent 的全部迁移，观测面板和排错都用它。

### 3.4.3 每个迁移由谁触发

**表 3.3 状态迁移在实现里由谁触发**

| 迁移 | 触发 | tianshud 做什么 | 代码 |
|---|---|---|---|
| NEW → READY | 调度器准入后 `Spawn` | 建 cgroup、写配额、出生即入组启动进程、开始监视退出 | `lifecycle.Spawn` |
| READY/ACTING → THINKING | Agent 发模型请求 | 请求进网关队列；用量回来后累加进 `usage` | `internal/api/llm.go` |
| READY/THINKING → WAITING | Agent 阻塞收信 | 信箱为空时才进 WAITING；同一 Agent 同时有几个收信请求算一个等待周期 | `lifecycle.BeginRecvWait` |
| WAITING → READY | 消息到达或收信超时 | 最后一个收信请求结束时回到 READY | 同上 |
| → SUSPENDED | 用户 `tsctl suspend` 或 PSI 反馈 | 先冻结 cgroup 并确认生效，再改状态；状态机不允许时回滚冻结 | `lifecycle.Suspend` |
| SUSPENDED → READY | 用户或 PSI 反馈 | 解冻后改状态 | `lifecycle.Resume` |
| → EXITED（done） | 进程以 0 退出 | 补读 `memory.peak`，记退出码 | `lifecycle.watch` |
| → FAILED（crash/oom） | 进程非 0 退出 | 比较 OOM 计数判断原因，异步通知监督者 | `lifecycle.watch` |
| → EXITED（killed/timeout） | 用户、任务超时 | 写 `cgroup.kill`，等退出监视收尸后改状态 | `lifecycle.Kill` |
| → FAILED（hang） | cgroup 被外部冻结；或开了 `hang_timeout_s` 后，Agent 活着、没有在途的接口请求、超时也没用过 CPU | 交监督者，和崩溃一样处理 | `lifecycle.UpdateUsage` |
| FAILED → READY | 监督者 | 回到检查点步号，退避后用原命令重启；崩溃时手上没确认的消息放回信箱 | `lifecycle.Restart` |

**ACTING 目前没有人写**，按局限处理。工具调用接口（`internal/api/tool.go`）只记工具调用次数，不把 Agent 迁到 ACTING，工具执行期间状态停在 THINKING，阶段区分靠工具事件和任务树。规划书表 3.2 里 THINKING → ACTING 由“收到工具调用请求”触发；要补就得在工具调用接口前后各迁移一次，并处理“工具执行时 Agent 并发发模型请求”的状态竞争，冻结后动生命周期不划算（12.11 刘金河、12.16 安南定）。

两个细节放在明细里：OOM 按本代进程的 `oom_kill` 增量归因，退出监视带进程代数、迟到的旧结果直接丢弃（`docs/notes/2026-12-16-第3章明细.md`）。

## 3.5 派生子 Agent

`POST /v1/agents` 带 `parent` 时就是派生，相当于 fork：

- 子 Agent 的 `memory.max` 不超过父 Agent 的（父有上限而子没写或写得更大时，取父的值），一个 Agent 不能靠派生绕开自己的内存配额；
- `workdir` 和 `task_id` 没写时继承父的；
- 上下文视图按引用继承（`inherit_ctx` 缺省为真，调 `ctxmgr.ForkTo`），只复制段 ID 列表、不复制正文，就是写时复制（6.3 节）。

派生出的子 Agent 进入监督树，挂在父 Agent 下面（3.6 节）。父 Agent 用 `GET /v1/agents/{id}/wait` 长轮询等子 Agent 到达某个状态，相当于 `waitpid`。场景一里 Planner 派生 Coder、Tester、Reviewer 三个角色，最后发「收工」通知、逐个 `wait` 回收（`docs/decisions.md` 2026-11-29 场景一条）。

## 3.6 监督树

### 3.6.1 策略和上限

故障隔离靠两样东西：沙箱让故障出不去（第 5 章），监督树决定故障之后怎么办。思路来自 Erlang：每个 Agent 都有一个监督者，监督者自己也被上一级监督，故障先由最近的监督者处理，处理不了才往上报。

**表 3.4 重启策略（`internal/lifecycle/supervisor`）**

| 策略 | 含义 | 适用 |
|---|---|---|
| `one_for_one`（缺省） | 只重启出故障的那个 Agent | 互相独立的 Agent，例如并行的几个 Analyst |
| `rest_for_one` | 重启出故障的 Agent，以及同一父 Agent 下比它晚创建的兄弟 | 流水线：Coder 坏了，Tester 手上的输入也作废 |
| `escalate` | 不重启，标为 EXITED 并把故障报给父 Agent | 关键 Agent，例如 Planner |

两道防“重启风暴”的闸：

- **窗口内次数**：同一个 Agent 在 60 秒窗口内失败超过 3 次（也就是重启 3 次都没救活）就不再重启，标为 EXITED，原因保留为 `crash` 或 `oom`。窗口外的旧失败不算，一个偶尔崩一次的长寿 Agent 不会因为累计次数被判死。`restarts` 字段另记累计次数，供观测和退出记录用。
- **指数退避**：每次重启前等 1、2、4 秒，最多 8 秒。

规划书 PDF 这里的窗口识别有损，实现按“3 次 / 60 秒”：`supervisor.go` 的缺省窗口是一分钟，`cmd/tianshud` 传入上限 3（12.11 刘金河确认）。

### 3.6.2 算法

监督者挂在生命周期模块的 `OnFailed` 钩子上，Agent 非 0 退出或 OOM 时异步调用（算法 3.1）：

1. 把这次失败记进该 Agent 的失败时刻列表，删掉窗口外的；
2. 策略是 `escalate`，或者窗口内失败次数超过上限：标为 EXITED；策略是 `escalate` 且有父 Agent 时，把“子 Agent 失败”作为父 Agent 的一次故障上报；
3. 否则确定受害者：`one_for_one` 只有它自己，`rest_for_one` 再加上晚创建的兄弟；
4. 对每个受害者：兄弟先 `Kill`；把 ACB 的 `step` 回退到最近检查点的步号（没有检查点就是 0）；退避；用原命令在同一个 ACB、同一个 cgroup 下重启。重启失败就标为 EXITED（crash），不再循环。

### 3.6.3 验证和现状

- 一个不停 `exit 1` 的 Agent 被重启 3 次后停止、显示 EXITED（crash），旁边的 Agent 不受影响：功能冻结检查第 3-4 项，12.10 openEuler 上通过（`docs/notes/2026-12-13-功能冻结检查.md`）。
- 重启前把最近检查点的步号写回 ACB、兄弟按 `rest_for_one` 一起重启、超过上限后上报：`TestCheckpointSiblingsAndEscalation`、`TestEscalateAfterMaxRestarts`；一次崩溃只恢复一次：`TestOneForOneRecoversOnce`；OOM 之后再崩溃按增量归因：`TestFaultOOMThenCrash`（见 `docs/notes/w2-runtime-verification.md`，!19）。
- 12.07 root 复验监督树包覆盖率 79.7%（`docs/notes/a-line-closeout.md`）。

- 12.16 补上两处恢复缺口：Agent 处理消息时崩溃，重启后手上那条没确认的消息放回信箱，新一代照样收到（!96，`TestInflightMessageSurvivesCrash`）；进程活着、没被冻结却长时间没有进展的 Agent 按 hang 重启，长轮询收信、等模型、等工具的不会被误判（!99，`TestStalledAgentIsRestarted`）。两条都在 openEuler 上通过。

**按代码现状**：策略都是缺省的 `one_for_one`，`SetStrategy` 只有测试在调，任务定义和 `POST /v1/agents` 里没有写策略的字段；`escalate` 只把失败报给父 Agent 一层，不继续往上冒泡；回到检查点只回退 ACB 的步号，上下文视图和工作目录的回滚由第 5、6 章的检查点负责（5.6 节）。

### 3.6.4 实测：内核 `kill_seq` 缺陷与规避

M2 组合用例暴露了一个内核缺陷：6.18.48 的 `clone3(CLONE_INTO_CGROUP)` 读 `kill_seq` 时读成了父组的值、比较时却用目标组的值，目标组一旦被 `cgroup.kill` 写过，之后 fork 进去的子进程都会被内核立刻杀掉。规避办法是 `Restart` 不沿用旧 cgroup，删掉重建、按 `ACB.Quota` 重填配额；修复后 `TestM2CombinationFaultSupervision`（kill → 重启 → 外部冻结 → hang → 再重启）通过。定位过程见明细和 `docs/notes/2026-12-12-m2-combination-tests.md`。

## 3.7 tianshud 自己崩了怎么办

### 3.7.1 对账

tianshud 也会崩。因为每次状态迁移都先写 SQLite，重启后它可以照着库重建 ACB，再和内核里的真实情况对账（`lifecycle.Recover`）：

1. 读出全部 ACB；EXITED 的只放回内存，不再处理；
2. 对其余的，看它的 cgroup 里还有没有进程；
3. **有进程**：Agent 还活着，收养。记下当前 OOM 计数作为基线，PID 取组里的第一个，状态保持库里的值。之后挂起、恢复、终止照常走 cgroup；
4. **没有进程，但有退出记录**（下一小节）：按记录里的退出码标为 EXITED（done 或 crash）；
5. **都没有**：Agent 在守护进程宕机期间死了，标为 FAILED（orphan）。

随后恢复任务表：调度器按库里的任务和依赖重建 DAG 和已占用的资源；RUNNING 的任务重新关联到它的根 Agent，根 Agent 已经失败的任务标为失败，还在跑的继续按原来的期限等它结束（期限从 Agent 的创建时刻算，不因守护进程重启而延长）。这一步放在开始监听 socket 和准入之前，**避免已经在跑的任务被重复准入、又起一份进程**。启动时还先试连一次 socket，已经有 tianshud 在监听就拒绝启动，免得两个守护进程抢同一批 Agent。

### 3.7.2 退出记录：收养的进程怎么知道退出码

收养来的进程不是新 tianshud 的子进程，`wait` 不到它的退出码。只看“组空了”分不出正常退出和崩溃。

办法是让每个 Agent 进程多一层很薄的父进程：`/bin/sh` 启动 Agent 命令、等它结束，把退出码原子地写进数据目录下的 `exits/<id>.<代数>`（先写临时文件再 `mv`），再以同样的退出码退出（`internal/lifecycle/exitrecord.go`）。命令参数逐个传给子进程，不经 shell 拼接。tianshud 不在的时候这层 shell 照样能收尸、记录，重启后读记录就知道 Agent 是正常结束还是崩了。文件名带代数，重启前后的记录不会混。

**反例**：没有退出记录时，守护进程宕机期间正常结束的 Agent 会被一律当成 orphan，它所在的任务被判失败，监督者还可能去重启一个已经完成的 Agent。

### 3.7.3 验证和边界

- `kill -9` 掉 tianshud 再启动，`tsctl ps` 显示的 Agent 和之前一致：功能冻结检查第 3-5 项，12.10 openEuler 上通过。
- 12.07 在 openEuler 真机以 root 复验：socket 提交任务、任务完成、关闭守护进程、重启后读出持久化结果，连续三次通过（`docs/notes/a-line-closeout.md`）。
- 已消失的非终态 Agent 记为 orphan；恢复时读 cgroup 出错会返回错误而不是静默跳过（`docs/notes/w2-runtime-verification.md`）。

这套机制覆盖的是**主机在线、守护进程重启**。主机重启以后进程都没了，续跑要靠第 5 章的检查点重建。还有几样状态在内存里、重启后不在：信箱以外的通信状态（订阅、黑板，见 7.11 节）、上下文句柄的接收授权（6.10 节）、监督者窗口内的失败计数。

## 3.8 接口

生命周期相关的接口（创建和派生、列出、信号、`wait`、迁移记录、任务）和对应的 `tsctl` 命令见 `docs/api.md`。root 调用方可以操作任何 Agent，Agent 进程只能以自己的身份调用（3.3 节）。

## 3.9 局限性

- **ACTING 状态没有记录**（3.4.3 节），观测面板分不出“在等模型”和“在跑工具”。
- **无进展检测是粗判**：`hang_timeout_s` 按“没有接口请求、CPU 也没涨”判定，缺省配置关闭、开发配置设 60 秒。睡死、死等能发现；在死循环里空转的 Agent 一直在用 CPU，仍只能靠任务的 `timeout_s` 兜底。
- **监督策略不可配置**，实际都是 `one_for_one`；`escalate` 只上报一层（3.6.3 节）。
- **`ctx_view`、`mailbox` 两个字段没有填写**（3.2.3 节）。
- **Agent 退出后不释放上下文视图**：生命周期模块还没有退出回调，`ctxmgr.Release` 接不上（6.10 节同一条）。
- **只覆盖守护进程重启**，主机重启后的续跑依赖检查点（3.7.3 节）。
- **单机**：ACB 和 cgroup 都在一台机器上，多机是未来工作（第 12 章）。
- 覆盖率：12.07 采样 ACB 100.0%、生命周期 64.3%、监督树 79.7%、cgroup 67.7%，来自不同轮次，最终发布前要在同一提交上复验（`docs/notes/a-line-closeout.md`）。

## 3.10 本章小结

- Agent = 进程 + cgroup + ACB：进程让内核能调度它，cgroup 让它的一切子进程可计量、可冻结、可一次杀掉，ACB 让它的身份跨越 PID 复用和守护进程重启。
- 表 3.2 列出了 ACB 和内核对象的一一对应；进程出生就在自己的 cgroup 里，身份由内核核对。
- 八个状态，全部迁移经过 `Transit`、先写日志再生效；实现比规划书多了 READY → FAILED 和 READY → WAITING 两条实测需要的边。
- 监督树按窗口内失败次数和指数退避重启崩溃的 Agent；守护进程崩溃后照库对账，用退出记录分清收养进程是正常结束还是崩溃。
