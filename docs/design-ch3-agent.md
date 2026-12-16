# 第 3 章 Agent 抽象与生命周期

> 执笔：安南（初稿代写，刘金河 12.11 逐条确认，12.16 起安南接管定稿）。对应评分：设计创新、功能完整性。

本章回答赛题第二条「设计统一的 Agent 执行抽象模型，明确其生命周期管理、状态转换及与操作系统资源之间的关系」。代码在 `internal/acb`、`internal/lifecycle`（含 `supervisor`）、`internal/cgroup`、`internal/store`；迁移的逐条说明、受控例外、内核缺陷的定位过程和压缩前的全文见 `docs/notes/2026-12-16-第3章明细.md`。

## 3.1 问题：框架里的 Agent 在内核眼里不存在

LangGraph、AutoGen 里的 Agent 是 Python 进程里的一个对象。操作系统只看得到这个进程，里面有几个 Agent、谁在等模型、谁在跑 `pytest`、谁占了 3 GB 内存，内核一概不知道。由此带来三个问题：**故障不隔离**，一个 Agent 死循环或内存泄漏，整个进程一起死；**没法单独控制**，想暂停最耗资源的那个 Agent 没有抓手；**用量说不清**，资源只能按进程统计。

天枢让 Agent 在内核里「有名有姓」：**进程**提供内核可调度的执行实体，**cgroup** 提供计量和控制的边界（挂起、恢复、终止直接写这个 Agent 的 `cgroup.freeze`、`cgroup.kill`，CPU、内存峰值、OOM 次数从它自己的 cgroup 读），**Agent 控制块（ACB）**保存跨请求、跨守护进程重启都要用的逻辑身份。三者缺一不可：

- **只有进程、没有 ACB**：PID 会被复用，守护进程重启后仅凭一个数字认不出原来的 Agent，父子关系、任务归属、重启次数无处保存。
- **只有 ACB、没有 cgroup**：Agent fork 出的编译器、测试进程逃出管理，挂起和终止会漏掉它们，内存也算不到 Agent 头上。
- **把 Agent 做成同一进程里的线程**：省掉了进程创建开销，但一个 Agent 的 OOM 会带走所有人。Agent 的节奏是秒级的模型调用，进程和陷入的开销可以忽略（一次陷入 tianshud 约 90 μs，见第 10 章 10.10 节）。

## 3.2 Agent 控制块

ACB 相当于进程的 PCB（`internal/acb/acb.go`），字段名就是接口里 JSON 的字段名（表 3.1）。所有字段都持久化到 SQLite（表 `acb`；状态迁移另记在只追加的表 `transitions` 里），WAL 模式加 5 秒忙等，读不挡写，并发写时排队而不是报错。

**表 3.1 ACB 的字段**

| 分组 | 字段（JSON 名） | 作用 |
|---|---|---|
| 身份 | `id`、`parent`、`role`、`task_id` | `id` 形如 `a-<递增号>`，重启后接着编；`parent` 构成监督树；`task_id` 关联调度器的任务 |
| 状态 | `state`、`priority`、`created`、`updated` | `state` 只能经 `lifecycle.Transit` 修改（3.4 节） |
| 内核对象 | `cgroup`、`pid`、`sandbox`、`quota` | 见表 3.2 |
| 上下文与权限 | `ctx_view`、`policy`、`mailbox` | 关联第 6 章的视图、第 8 章的能力表、第 7 章的信箱 |
| 重启所需 | `cmdline`、`workdir` | 监督者重启和崩溃恢复要用原命令和工作目录重新起进程 |
| 统计与容错 | `usage`、`step`、`restarts`、`exit_code`、`exit_reason` | `usage` 含 token、模型和工具调用次数、CPU、内存峰值；`step` 是检查点步号；`exit_reason` 取 `done`、`killed`、`oom`、`timeout`、`crash` |

**设计决定：接口冻结后只加不改。** ACB 是三条线共用的：调度器写 `priority` 和 `quota`，网关累加 `usage`，沙箱写 `sandbox`，面板读全部字段，字段一改名三个人的代码同时坏。所以 ACB 和接口在 2026-12-03 一起冻结，之后只允许增加可缺省的字段（`docs/decisions.md`「接口冻结基线」，签核见 `docs/notes/2026-12-11-接口冻结签核.md`）。冻结后加的 `cmdline`、`workdir` 都是规划书缺的：没有原命令，监督者只能重启一个「空壳」；没有工作目录，重启后回不到被修的库。`ctx_view`、`mailbox` 两个字段在冻结的接口里但不填写：上下文管理器和总线直接以 Agent ID 为键，一个 Agent 只有一个视图、一个信箱；字段留给以后一个 Agent 持有多个视图的情况。不在派生时填成 Agent ID，是因为至今没有消费者，填进去等于给它们一个没人验证过的语义。

## 3.3 和内核对象的对应

表 3.2 就是赛题要求的「与操作系统资源之间的关系」。

**表 3.2 ACB 和内核对象的对应关系**

| ACB 字段或操作 | 对应的内核对象 | 实现说明 |
|---|---|---|
| `cgroup`、`pid` | `/sys/fs/cgroup/tianshu/a-<id>/`，Agent 和它的全部子进程都在里面；主进程（收养时取 `cgroup.procs` 里的第一个） | 进程出生就在 cgroup 里（`clone3(CLONE_INTO_CGROUP)`，第 9 章 9.2.1 节） |
| `quota` | `cpu.weight`、`memory.high`、`memory.max`、`pids.max` | 子 Agent 的 `mem_max` 不超过父 Agent 的；调度类别也经 `cpu.weight` 折算（第 4 章 4.7 节） |
| `usage`、OOM 判定 | `cpu.stat`、`memory.peak`、`memory.events` 的 `oom_kill` | 每秒采样、退出时补读；OOM 按本代进程的增量归因 |
| 挂起、恢复、终止 | `cgroup.freeze`（轮询 `cgroup.events` 确认生效）、`cgroup.kill`（一次杀掉整棵子树） | 冻结 2 秒内不生效报错；没有 `cgroup.kill` 的老内核逐个 SIGKILL |
| 工具调用、`sandbox` | 每次调用一个 cgroup `tianshu/calls/<call>`；L1 是 bubblewrap 进程，L3 是 Firecracker 进程 | 规划书是嵌在 Agent 下的 `a-<id>/tc-<n>/`；分开是为了让 eBPF 单独认领这次调用，Agent 的冻结和统计也只覆盖 Agent 自己（第 5、8 章） |

两处实测教训：控制器要在 `/sys/fs/cgroup` 和 `/sys/fs/cgroup/tianshu` **两级**的 `cgroup.subtree_control` 都打开 `+cpu +memory +pids`，只开一层时子组的 `cpu.weight` 打开报 `EACCES`，看起来像权限问题；**先启动进程再写 `cgroup.procs`**（规划书的退路）会有一个窗口，进程在这期间 fork 的子进程永远在 cgroup 外面。Agent 的身份由内核核对（`SO_PEERCRED` 加 `/proc/<pid>/cgroup`，第 8 章 8.2 节），不信请求头里自报的 ID。

## 3.4 状态机

图 3.1 是 Agent 的状态机。和进程的五状态模型对照：READY 是就绪，THINKING 和 ACTING 合起来相当于运行，WAITING 是阻塞，EXITED 相当于僵尸态（ACB 保留，等父 Agent 回收）；多出来的 SUSPENDED 和 FAILED 对应挂起和故障。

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

实现比规划书多了两条边，都是实测逼出来的：**READY → FAILED**，进程还没发出第一次模型请求就崩溃（命令写错、工具启动失败）是最常见的失败形态，没有这条边退出监视就没法把它标成 FAILED；**READY → WAITING**，场景一里 Coder、Tester、Reviewer 启动后第一件事就是等 Planner 派活。

**唯一的修改入口。** 所有状态修改都经过 `Transit(id, to, reason)`：查表、往 `transitions` 追加一行、写 ACB、唤醒等在这个 Agent 上的 `wait`；三处受控的例外（强制终止、重启后的 orphan、收养）写在 `transitLocked` 里。**为什么这么严**：第 5 章的故障恢复和第 8 章的审计都假设状态变化都有记录，有模块绕过 `Transit` 直接改状态，崩溃恢复时库里的状态和实际不符，审计链上也少一环。

**表 3.3 状态迁移由谁触发**

| 迁移 | 触发 | tianshud 做什么 |
|---|---|---|
| NEW → READY | 调度器准入后 `Spawn` | 建 cgroup、写配额、出生即入组启动进程、开始监视退出 |
| → THINKING | Agent 发模型请求 | 请求进网关队列，用量累加进 `usage` |
| ↔ WAITING | Agent 阻塞收信；消息到达或超时 | 信箱为空时才进 WAITING，几个并发收信算一个等待周期 |
| ↔ SUSPENDED | 用户 `tsctl suspend`/`resume` 或 PSI 反馈 | 先冻结并确认生效再改状态，状态机不允许时回滚冻结 |
| → EXITED（done） | 进程以 0 退出 | 补读 `memory.peak`，记退出码 |
| → FAILED（crash、oom） | 进程非 0 退出 | 比较 OOM 计数判断原因，通知监督者 |
| → EXITED（killed、timeout） | 用户、任务超时 | 写 `cgroup.kill`，收尸后改状态 |
| → FAILED（hang） | cgroup 被外部冻结；或开了 `hang_timeout_s` 后，Agent 活着、没有在途的接口请求、超时也没用过 CPU | 交监督者，和崩溃一样处理 |
| FAILED → READY | 监督者 | 回到检查点步号，退避后用原命令重启；崩溃时手上没确认的消息放回信箱 |

**ACTING 目前没有人写**：工具调用接口只记次数，不把 Agent 迁到 ACTING，工具执行期间状态停在 THINKING，阶段区分靠工具事件和任务树。要补就得在工具调用前后各迁移一次，并处理「工具执行时 Agent 并发发模型请求」的竞争，冻结后动生命周期不划算（12.11 刘金河、12.16 安南定）。

## 3.5 派生子 Agent

`POST /v1/agents` 带 `parent` 就是派生，相当于 fork：子 Agent 的 `memory.max` 不超过父 Agent 的，一个 Agent 不能靠派生绕开自己的内存配额；`workdir`、`task_id` 没写时继承父的；上下文视图按引用继承，只复制段 ID 列表、不复制正文（写时复制，第 6 章 6.3 节）。子 Agent 挂在父 Agent 下面进入监督树；父 Agent 用 `GET /v1/agents/{id}/wait` 长轮询等子 Agent 到达某个状态，相当于 `waitpid`。生命周期接口的完整说明见 `docs/api.md`。

## 3.6 监督树

故障隔离靠两样东西：沙箱让故障出不去（第 5 章），监督树决定故障之后怎么办。思路来自 Erlang：每个 Agent 都有一个监督者，故障先由最近的监督者处理，处理不了才往上报。

**表 3.4 重启策略（`internal/lifecycle/supervisor`）**

| 策略 | 含义 | 适用 |
|---|---|---|
| `one_for_one`（缺省） | 只重启出故障的那个 Agent | 互相独立的 Agent，例如并行的几个 Analyst |
| `rest_for_one` | 再加上同一父 Agent 下比它晚创建的兄弟 | 流水线：Coder 坏了，Tester 手上的输入也作废 |
| `escalate` | 不重启，标为 EXITED 并把故障报给父 Agent | 关键 Agent，例如 Planner |

监督者挂在生命周期的 `OnFailed` 钩子上（算法 3.1）：记下这次失败、删掉 60 秒窗口外的旧失败；窗口内失败超过 3 次或策略是 `escalate` 时标为 EXITED（`escalate` 再上报父 Agent）；否则对每个受害者（兄弟先 `Kill`）把 ACB 的 `step` 回退到最近检查点的步号，按 1、2、4、最多 8 秒指数退避，用原命令在同一个 ACB 下重启。**为什么按窗口计数而不按累计**：一个偶尔崩一次的长寿 Agent 不该因为累计次数被判死，而连续崩溃的要尽快停下，免得重启风暴。

验证：不停 `exit 1` 的 Agent 重启 3 次后停止、旁边的 Agent 不受影响（冻结检查第 3-4 项）；兄弟一起重启、超限上报、一次崩溃只恢复一次、OOM 之后再崩溃按增量归因都有测试（!19）。12.16 补上两处恢复缺口：Agent 处理消息时崩溃，重启后手上那条没确认的消息放回信箱（!96）；进程活着却长时间没有进展的 Agent 按 hang 重启，长轮询收信、等模型、等工具的不会被误判（!99）。两条都在 openEuler 上通过。M2 组合用例还暴露了一个内核缺陷：6.18.48 的 `clone3(CLONE_INTO_CGROUP)` 比较 `kill_seq` 时用错了组，目标组被 `cgroup.kill` 写过以后，fork 进去的子进程会被立刻杀掉；规避办法是 `Restart` 删掉旧 cgroup 重建、按 `quota` 重填配额（`docs/notes/2026-12-12-m2-combination-tests.md`）。

## 3.7 tianshud 自己崩了怎么办

每次状态迁移都先写 SQLite，所以 tianshud 重启后可以照着库重建 ACB，再和内核里的真实情况对账（`lifecycle.Recover`）：cgroup 里还有进程的 Agent 还活着，**收养**，之后挂起、恢复、终止照常走 cgroup；没有进程但有**退出记录**的，按记录里的退出码标为 EXITED；都没有的，是在守护进程宕机期间死了，标为 FAILED（orphan）。退出记录由包在 Agent 命令外面的一层很薄的 `/bin/sh` 写：它等 Agent 结束，把退出码原子地写进 `exits/<id>.<代数>`，tianshud 不在时也照样记录（第 9 章 9.2.2 节）。**如果没有退出记录**，宕机期间正常结束的 Agent 会一律被当成 orphan，任务被判失败，监督者还可能去重启一个已经完成的 Agent。

随后恢复任务表：调度器按库里的任务和依赖重建 DAG 和已占用的资源，RUNNING 的任务重新关联到它的根 Agent，期限从 Agent 的创建时刻算、不因重启而延长。这一步放在开始监听和准入之前，**避免已经在跑的任务被重复准入、又起一份进程**；启动时先试连一次 socket，已经有 tianshud 在监听就拒绝启动。`kill -9` 掉 tianshud 再启动，`tsctl ps` 和之前一致（冻结检查第 3-5 项，openEuler 上通过）。

## 3.8 局限性

- **ACTING 状态没有记录**（3.4 节），观测面板分不出「在等模型」和「在跑工具」。
- **无进展检测是粗判**：`hang_timeout_s` 按「没有接口请求、CPU 也没涨」判定，缺省配置关闭、开发配置设 60 秒；在死循环里空转的 Agent 一直在用 CPU，仍只能靠任务的 `timeout_s` 兜底。
- **监督策略不可配置**：任务定义和创建接口里没有写策略的字段，实际都是 `one_for_one`；`escalate` 只上报一层，不继续往上冒泡；回到检查点只回退 ACB 的步号，上下文和工作目录的回滚由第 5、6 章的检查点负责。
- **`ctx_view`、`mailbox` 两个字段没有填写**（3.2 节）；Agent 退出后不释放上下文视图（第 6 章 6.8 节同一条）。
- **只覆盖守护进程重启**：主机重启后进程都没了，续跑要靠检查点重建；订阅、黑板、句柄的接收授权、监督者窗口内的失败计数在内存里，重启后不在。
- **单机**：ACB 和 cgroup 都在一台机器上，多机是未来工作（第 12 章）。

## 3.9 本章小结

Agent = 进程 + cgroup + ACB：进程让内核能调度它，cgroup 让它的一切子进程可计量、可冻结、可一次杀掉，ACB 让它的身份跨越 PID 复用和守护进程重启。表 3.2 列出了 ACB 和内核对象的对应；八个状态的全部迁移经过 `Transit`、先写日志再生效，实现比规划书多了两条实测需要的边；监督树按窗口内失败次数和指数退避重启崩溃的 Agent；守护进程崩溃后照库对账，用退出记录分清收养进程是正常结束还是崩溃。
