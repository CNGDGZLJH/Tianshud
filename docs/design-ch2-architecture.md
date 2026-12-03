# 第 2 章 总体设计

> 初稿，执笔：安南。对应评分：设计创新、工程实现质量。
> 本章讲设计主线怎么落到模块、模块之间怎么协作、一次任务的完整路径；每个模块的细节在第 3 到 8 章。
> 接口以 `docs/api.md` 为准，本章只列骨架。标「【待定】」的地方等队内决定。

## 2.1 设计主线：把 Agent 当进程来管

第 1 章那句话「Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备」展开就是表 2.1。左边是操作系统教科书里的概念，右边是它们在天枢里的对应物，最后一列是落地的代码。

**表 2.1 设计类比与对应的模块**

| 操作系统 | 天枢 | 落到哪里 |
|---|---|---|
| 进程与 PCB | Agent 与 ACB：统一的状态机（NEW、READY、THINKING、ACTING、WAITING、SUSPENDED、FAILED、EXITED，定义在 `internal/acb/acb.go`），每个 Agent 一棵 cgroup 子树 | `internal/acb`、`internal/lifecycle`、`internal/cgroup`（第 3 章） |
| `fork` 与写时复制 | 派生子 Agent 时上下文视图按引用继承，追加时才复制出新版本 | `internal/ctxmgr` 的视图分叉（第 6 章） |
| 虚拟内存与分页 | 上下文分段、按内容去重、跨 Agent 共享；超预算时换出、压缩，需要时按行换入 | `internal/ctxmgr`（第 6 章） |
| 系统调用 | 工具调用陷入 tianshud：查能力表、进沙箱执行、单独记账、写审计 | `internal/policy`、`internal/sandbox`、`internal/obs`（第 5、8 章） |
| 设备与 I/O 调度 | 模型请求统一排队：按后端限流、按优先级和缓存亲和性出队、全局 token 上限 | `internal/gateway`（第 4、6 章） |
| 调度器 | 两级调度：用户态按任务 DAG 的关键路径和资源向量准入，内核态把决定落到 cgroup（`cpu.weight`、冻结） | `internal/sched`（第 4 章） |
| 进程隔离、信号 | 分级沙箱加监督树，microVM 快照回滚 | `internal/sandbox`、`internal/lifecycle/supervisor`（第 5 章） |
| 管道与共享内存 | 信箱、发布订阅、黑板；消息里只传上下文句柄，不复制全文 | `internal/bus`（第 7 章） |

**为什么是运行时这一层，而不是框架层或内核层。** 放在框架层（给 LangGraph 写插件），每个框架都要做一遍，而且框架进程本身不受约束，Agent 想绕过就能绕过；放在内核层（改调度器、加系统调用），开发和评测的代价都太高，也没法用发行版内核复现。运行时这一层正好既懂 Agent 语义（任务 DAG、上下文、工具），又能用内核已有的扩展点（cgroup、eBPF、KVM）把决定落实下去，Agent 也绕不过它：Agent 进程拿不到 API 密钥，执行命令只能请 tianshud 代办。

## 2.2 架构

天枢由一个守护进程 `tianshud`（Go，单个二进制）和若干客户端组成（第 1 章图 1.1）。

- **控制面**决定「谁、何时、用多少」：
  - 生命周期：维护 ACB 和状态机，派生、挂起、恢复、终止 Agent，监督树负责重启。
  - 调度器：任务 DAG、动态任务、资源准入、优先级，PSI 反馈环在压力大时降权或挂起。
  - 上下文管理器：段与视图、稳定前缀、换出与压缩。
  - 通信总线：信箱、发布订阅、黑板，持久化到 SQLite，重启后未投递的消息重投。
- **执行面**负责「在哪、怎么、能不能」：
  - 沙箱管理：L1 是 bubblewrap 加临时 cgroup，L3 是 Firecracker microVM 和快照。
  - 策略引擎：按角色的能力表（`policies/*.yaml`），审计记录带统一序号。
  - 模型网关：DeepSeek、vLLM、模拟服务三种后端，限流、优先级出队、记账、缓存亲和、KV 准入。
  - 观测：事件按 Agent 分发，经 SSE 推给面板和 Agent 自己。
- **持久层**是一个 SQLite 文件（WAL 模式）：ACB、状态转换、任务、未投递的消息、检查点、审计都在这里，tianshud 崩溃重启后据此恢复。
- **客户端**：
  - Python SDK（`sdk/python`，只用标准库）
  - LangGraph、AutoGen 适配器（`adapters/`）
  - 命令行 `tsctl`
  - 观测面板（`web/`）

**模块的负责人和代码位置**

| 模块 | 负责 | 代码 |
|---|---|---|
| 生命周期、ACB、监督树 | 刘金河 | `internal/acb`、`internal/lifecycle`、`internal/cgroup`、`internal/store` |
| 调度器 | 刘金河 | `internal/sched`、`cmd/tianshud/feedback.go` |
| 通信总线 | 刘金河 | `internal/bus` |
| 沙箱、策略、审计 | 王浩 | `internal/sandbox`、`internal/policy`、`internal/obs`、`policies/`、`guest/` |
| 上下文管理器、模型网关 | 安南 | `internal/ctxmgr`、`internal/gateway` |
| 接口层 | 共用 | `internal/api`（HTTP 路由、鉴权）、`cmd/tianshud`（装配） |
| SDK、适配器、场景、评测、面板 | 安南 | `sdk/`、`adapters/`、`scenarios/`、`bench/`、`web/` |

## 2.3 接口：像系统调用一样窄

Agent 和 tianshud 之间只有一种通道：**Unix socket 上的 HTTP 加 JSON**，事件流用 SSE。选它而不选 gRPC，是因为 `curl --unix-socket` 就能调试，Python 只用标准库就能写 SDK，LLM 生成的客户端代码也不容易写错。

**表 2.2 主要接口**（完整说明见 `docs/api.md`）

| 类别 | 接口 | 对应的「系统调用」 |
|---|---|---|
| 生命周期 | `POST /v1/agents`、`GET /v1/agents/{id}`、`GET /v1/agents/{id}/wait`、`POST /v1/agents/{id}/signal` | `fork`/`exec`、`wait`、`kill`、`SIGSTOP`/`SIGCONT` |
| 任务 | `POST /v1/tasks`、`GET /v1/tasks/{id}`、`POST /v1/tasks/{id}/complete` | 提交作业 |
| 模型 | `POST /v1/agents/{id}/llm` | 设备 I/O |
| 工具 | `POST /v1/agents/{id}/tool` | 系统调用 |
| 上下文 | `POST /v1/ctx/segments`、`GET /v1/ctx/segments/{id}`、`POST /v1/agents/{id}/ctx` | `mmap`、读页 |
| 通信 | `POST /v1/bus/send`、`POST /v1/bus/publish`、`POST /v1/bus/subscribe`、`GET /v1/bus/recv`、`GET`/`PUT /v1/board/{key}` | 管道、共享内存加 CAS |
| 观测 | `GET /v1/events` | `inotify`、跟踪 |

**身份由内核说了算。** tianshud 接受连接时用 `SO_PEERCRED` 取对端的 uid 和 pid，再读 `/proc/<pid>/cgroup`：调用方必须位于 `/tianshu/` 子树里，也就是它本身是某个 Agent 的进程；请求头里的 `X-Agent-Id` 还要和 ACB 记录的 cgroup 对上。所以 Agent A 冒充不了 Agent B，即使拿到了对方的 ID。只有 root（运维和 `tsctl`）可以提交宿主程序、管理别人的信箱。如果不这样做，一个被提示注入劫持的 Agent 只要在请求头里换个 ID，就能用别人的能力表执行工具。

**模型和工具都只返回句柄。** 模型回复存成历史段，工具输出存成工具结果段，接口只回段 ID（工具结果）或正文加用量（模型）。Agent 要把结果交给别人时传句柄，接收方映射进自己的视图，正文全系统只存一份（第 6、7 章）。

## 2.4 一次任务的完整路径

以场景一的一个任务为例：Planner、Coder、Tester、Reviewer 四个 Agent 合作修复 humanize 库里的一个 bug，隐藏测试全部通过才算成功。图 2.1 是其中「Coder 调用一次模型、执行一次工具、把补丁交给 Tester」这一段。

```mermaid
sequenceDiagram
  participant C as Coder（Agent 进程）
  participant D as tianshud
  participant G as 模型网关
  participant S as 沙箱
  participant K as 内核
  C->>D: POST /llm（新消息）
  D->>D: 核对身份（SO_PEERCRED + cgroup）<br/>READY→THINKING，新消息存段进视图
  D->>G: 按视图拼 messages（稳定前缀在前）
  G->>G: 按后端限流，按优先级、缓存亲和出队
  G-->>D: 回复：调用 bash，用量
  D-->>C: tool_call，回复存成历史段
  C->>D: POST /tool（bash）
  D->>D: 查能力表，写审计，THINKING→ACTING
  D->>S: 在工具专属的临时 cgroup 里执行
  S->>K: 系统调用（eBPF 观测、拦截）
  S-->>D: 退出码、输出
  D-->>C: 结果句柄（工具结果段）
  C->>D: POST /bus/send（to=Tester，refs=[补丁段]）
  D->>D: 核对发送方能分享这些段，投递前落盘
  D-->>C: 200（对方信箱满时 429 背压）
```

**图 2.1 一次模型调用、一次工具调用和一次交接的完整路径。**

整个任务的过程：

1. **提交任务。** 场景脚本以 root 身份 `POST /v1/tasks`，带上 Planner 程序的 argv 和库的工作目录。调度器检查依赖和资源向量，能准入时启动 Planner：建 cgroup，设好 `TIANSHU_AGENT_ID`，ACB 记下任务 ID 和工作目录。
2. **派生队伍。** Planner 读 issue、写修复计划（各存成一个 task 段），`POST /v1/agents` 派生 Coder、Tester、Reviewer。子 Agent 继承任务 ID、工作目录和上下文视图（写时复制）。队伍名单用 CAS 写到黑板上。
3. **派活。** Planner 给 Coder 发消息，`refs` 里只放 issue 和计划两个段的句柄；Coder 收信时 tianshud 给它授权，它把这两个段映射进自己的视图，正文不复制。
4. **干活。** Coder 反复调用模型和工具（图 2.1），补丁交给 Tester；Tester 在同一份工作副本上跑测试，把结果交给 Reviewer；Reviewer 不通过就带着审查意见段打回 Coder，最多三轮（`scenarios/swe/agents/common.py` 的 `MAX_ROUNDS = 3`）。
5. **结束。** Reviewer 通过后通知 Planner，各 Agent 退出（EXITED），任务标记完成。全过程的状态转换、模型和工具用量都记在 ACB 和 SQLite 里，`tsctl ps` 和观测面板实时可见。
6. **出错时。** 某个 Agent 崩溃，监督树决定是否重启（!19 改成按时间窗口内的失败次数判断，重启前把最近的检查点写回 ACB）；危险的 L3 工具执行前打快照，出错回滚。单个 Agent 的故障不影响其他 Agent。

## 2.5 几个关键的设计决定

每个决定都写了「如果不这样会怎样」。完整的决定记录在 `docs/decisions.md`。

| 决定 | 为什么 | 如果不这样 |
|---|---|---|
| 一个守护进程，而不是给每个 Agent 一个库 | 调度、共享、配额都需要全局视角；Agent 进程拿不到密钥和宿主权限，绕不过去 | 每个 Agent 各自限流、各自缓存，四个 Agent 的相同前缀各算一遍，谁也管不住谁 |
| 身份由 cgroup 认定，不信请求头 | 内核给的 pid 和 cgroup 伪造不了 | 被劫持的 Agent 换个请求头就能冒充别人 |
| 消息只传句柄 | 正文全系统一份，接收方的视图只多一个引用 | 框架里一条消息发给谁就把整段历史拷给谁，token 随 Agent 数线性增长（E5） |
| 段按内容去重，视图分版本 | 共享前缀天然对齐，分叉、回滚、压缩都是生成新版本 | 每个 Agent 一个消息列表，前缀命不中缓存，压缩后没法回滚 |
| 模型调用进网关排队 | 能按 Agent 的优先级、缓存亲和性和 KV 容量统一安排 | 并发请求互相挤掉 KV cache，关键路径上的 Agent 被非关键的拖慢 |
| 状态全部落 SQLite | 单个文件，WAL 模式崩溃后可恢复，评委不用装数据库 | tianshud 一重启，未投递的消息和检查点全丢 |
| 机制实验一律用模拟模型服务 | 模拟服务按 token 数模拟延迟，并模拟前缀缓存，结果可重复、不花钱 | 真模型的随机性淹没机制带来的差异，费用也控制不住 |

## 2.6 扩展点

为了工程质量和后续工作，五个最可能变化的地方都做成了接口：

| 扩展点 | 接口 | 位置 | 现在的实现 |
|---|---|---|---|
| 内核调度落地 | `sched.Enforcer` | `internal/sched/enforcer.go` | `noop`、`cgroup`（`cpu.weight`、冻结）；sched_ext【待定：内核路线】 |
| microVM 后端 | `sandbox.VMBackend` | `internal/sandbox/sandbox.go` | Firecracker |
| 模型后端 | `gateway.Backend` | `internal/gateway/gateway.go` | OpenAI 兼容接口：DeepSeek、vLLM、模拟服务 |
| 上下文压缩策略 | `ctxmgr.Compressor` | `internal/ctxmgr/ctxmgr.go` | 算法 6.1：换出、丢弃、摘要、重置（!26） |
| 能力表 | `policies/*.yaml` 与 `policy.Checker` | `internal/policy/policy.go` | Planner、Coder、Tester、Reviewer 四个角色 |

框架也是扩展点：新的 Agent 框架只要像 `adapters/` 里那样换掉模型客户端和工具执行，就能跑在天枢上。

## 2.7 局限

- **只做单机。** 多机编排留给第 12 章。
- **内核调度和 LSM 取决于内核版本。** openEuler 24.03 LTS SP3 是 6.6 内核（`6.6.0-132.0.0.111.oe2403sp3`），没有 sched_ext，也没有编进 Landlock（体检结果见 `docs/env.md`）。内核路线【待定】：要么自编 6.12 以上的内核，要么调度只经 cgroup 落地、LSM 用 eBPF LSM 和退路。
- **身份认定依赖 cgroup 布局。** Agent 进程必须留在 tianshud 分给它的 cgroup 里；Agent 自己再起的子进程也在同一个 cgroup 里，在天枢看来就是同一个 Agent（框架适配器因此让每个节点在 tianshud 派生的子 Agent 里跑，见 `adapters/langgraph/README.md`）。
- **上下文视图只增不减。** 框架自己截短历史时，旧段只能交给 tianshud 的压缩处理，不能由框架直接删。
- **运行时本身有开销**：每次模型、工具调用多一次本地 HTTP 往返和一次 SQLite 写入。量化见 E7。

## 2.8 代码现状：各合并请求落地了什么

截至 2026-12-03，GitLab 上的合并请求和它们落地的模块如下（「已合并」指进了 main；「待审」的按队里的规矩，审查人留言「已审」后合并）。定稿时按 `v1.0` 标签重写这一节，并补上第 9 章的代码规模统计。

**已合并**

| MR | 负责 | 落地的内容 | 对应章节 |
|---|---|---|---|
| !1 | 王浩 | 角色能力表、分级只读沙箱、Firecracker 执行前快照 | 5、8 |
| !2 | 刘金河 | SQLite WAL 持久层（ACB、状态转换、检查点三张表） | 3 |
| !3、!7 | 刘金河 | ACB 字段与状态迁移；生命周期管理、监督树重启策略、恢复 | 3 |
| !4 | 刘金河 | cgroup v2 封装 | 3、4 |
| !5、!8 | 刘金河 | 任务 DAG、HEFT rank、优先级 $p(t)$、准入；PSI 门控与 `CgroupEnforcer` | 4 |
| !9、!10 | 刘金河 | 通信总线（信箱、发布订阅、黑板 CAS，SQLite 持久化）；表 2.1 接口落地、PSI 反馈接线 | 7、2.3 |
| !12 | 王浩 | Agent 工具调用、审计、实时事件（11.29 首版验收） | 5、8 |
| !6、!13、!14 | 安南 | 骨架对齐规划书；openEuler 环境报告；3090 上 vLLM 起停与指标抓取 | 9 |
| !15 | 安南 | 模型网关：限流、优先级出队、记账、全局 token 上限，接通 `/v1/agents/{id}/llm` | 4.6、6 |
| !16 | 安南 | 场景一的四个角色和 5 个任务，SDK 的通信原语 | 10 |
| !17 | 刘金河 | 按任务的 argv 和工作目录启动 Agent，阻塞收信时状态联动 | 3 |

**待审**

| MR | 负责 | 内容 | 对应章节 |
|---|---|---|---|
| !18 | 王浩 | M1 只读工具 `list_dir`、`grep`，三个角色的能力表，kill 与 OOM 故障验证 | 5、8 |
| !19 | 刘金河 | 监督树恢复、PSI 权重还原、消息投递与句柄授权的修复 | 3、4、7 |
| !21、!26 | 安南 | 上下文管理器第 1 到 4 步（段存储、视图版本、稳定前缀、换出与 `ctx_read`）；算法 6.1 压缩 | 6 |
| !22 | 安南 | 网关的缓存亲和出队与 KV 准入 | 6.6 |
| !20 | 安南 | 实验框架（run、collect）和八个实验的画图脚本 | 10 |
| !23 | 安南 | 观测面板：四个视图，SSE 实时刷新 | 8.7 |
| !24 | 安南 | 场景一扩到 20 个任务，场景三的合成负载生成器 | 10 |
| !25 | 安南 | M1 联调记录和差距清单 | 10 |
| !28、!29 | 安南 | B0 对照组（LangGraph 版场景一、二）；场景二的数据、任务和天枢版 | 10 |
| !30 | 安南 | LangGraph、AutoGen 框架适配 | 1.2、9 |
| !27 和本章 | 安南 | 设计文档第 6 章、第 1 和 2 章初稿 | — |

**还没有落地的**（M1 验收和功能冻结前要补）：

- Coder、Tester 用的 `bash` 受限执行器（王浩，`internal/sandbox/README.md` 的「M1 受限执行方案」）。
- 内核路线和 sched_ext 策略（刘金河，`docs/decisions.md`「待定」）。
- eBPF LSM 拦截和攻防演示（王浩，第 8 章）。
- 场景一在真 tianshud 上从头跑到尾（!25 的差距清单）。
