# 第 4 章 资源感知调度

> 初稿由安南代写（12.10），依据仓库代码和验收记录；刘金河 12.11 在 #13 里逐条确认，12.16 起 A 线由安南接管后定稿。
> 对应评分：设计创新、性能优化。对应赛题要求第一条：“实现面向多智能体的任务调度机制，支持任务依赖、动态生成任务及资源感知调度策略”。
> 代码：`internal/sched`（DAG、优先级、准入、PSI、Enforcer）、`bpf/sched_tianshu.bpf.c` 与 `bpf/scx_tianshu.c`（sched_ext 策略与加载器）、`cmd/tianshud/feedback.go`（反馈环）、`cmd/tianshud/capacity.go`（容量配置）、`tools/scx_policy.py`（LLM 生成策略）。模型网关的调度归第 6 章（6.6 节）。
> 记录：`docs/notes/w2-sched-bus.md`、`docs/notes/2026-12-04-第3周scx.md`、`docs/notes/a-line-closeout.md`、`docs/notes/w4-e1-e8.md`；内核路线见 `docs/decisions.md` 2026-12-03 条。实验数字以第 10 章为准。
> E1 的完整表格和分析、规划书代码和 6.18 内核的差异表、接口与配置一览移到了 `docs/notes/2026-12-16-第4章明细.md`。

## 4.1 争的是什么资源

多个 Agent 一起跑，争的不只是 CPU。表 4.1 是天枢要管的五种资源（规划书表 4.1）。

**表 4.1 调度管的五种资源**

| 资源 | 为什么会不够 | 抓手 | 在哪里实现 |
|---|---|---|---|
| 内存 | 每次工具调用（编译、跑测试、装依赖）都可能吃掉几 GB | 准入、`memory.max`、PSI | 本章 4.5、4.6 节 |
| CPU | 多个 Agent 同时编译、跑测试 | `cpu.weight`、sched_ext | 本章 4.7 节 |
| 模型并发与速率 | 云端 API 有并发和每分钟 token 限额，超了报 429，Agent 白等 | 令牌桶、优先级出队 | 网关，6.6 节 |
| GPU 的 KV cache | 本地推理时同时在跑的请求总长度超过 KV 容量，推理引擎要抢占、重算 | KV 准入 | 网关，6.6 节 |
| microVM | 每个 microVM 占一块内存，快照池大小有限 | 快照池 | 第 5 章 |

规划书引用的 AgentCgroup 测量（144 个软件工程任务）给了两条结论：OS 层的执行（工具调用、容器和 Agent 初始化）占端到端延迟的 55% 到 60%（arXiv 现行 v3；v1、v2 摘要写的是 56% 到 74%）；瓶颈主要是内存而不是 CPU。所以天枢的调度把**内存放在第一位**，CPU 的分级是第二位的。第 10 章 E1 的结果也是这样：低内存档上起作用的是内存准入，sched_ext 在那个负载上没有可测的增量（4.8 节、10.5 节）。

## 4.2 两级调度的结构

调度分成两级（图 4.1）。用户态调度器看得到任务之间的依赖和每个 Agent 的语义（谁在关键路径上、谁在等消息），决定“谁先谁后、谁能进来”；内核看得到每个线程的实时运行情况，负责执行。两级之间只有一个很窄的接口：用户态把每个 Agent 的 cgroup 标成关键、普通、后台三类之一，内核按类别分配 CPU。

```mermaid
flowchart LR
    subgraph U[用户态 tianshud]
        D[任务 DAG<br/>依赖与动态派生] --> P[优先级<br/>关键路径加老化]
        P --> A[准入控制<br/>五维资源向量]
        F[PSI 反馈<br/>暂停、降级、挂起]
    end
    subgraph K[内核]
        C[cgroup v2<br/>cpu.weight 与 memory.max]
        S[sched_ext<br/>三级队列]
    end
    A -- Spawn --> C
    A -- 类别 --> E{Enforcer}
    F -- 类别、冻结 --> E
    E -- 路线二 --> S
    E -- 路线三 --> C
    C -.->|memory.pressure| F
```

**图 4.1 两级调度。** 实线是决策的流向，虚线是内核反馈回来的内存压力。

**为什么分两级、不全放进内核**：任务依赖、角色、谁在等消息这些语义只有运行时知道，放进 eBPF 既难表达又难调试；反过来，线程级的抢占和时间片只有内核能做。分开以后，**换内核路线时，DAG、准入、PSI 和生命周期都不用动**，只换一个 `Enforcer` 实现（4.7 节）。比赛机器上用 sched_ext，没有 sched_ext 的机器上退回 `cpu.weight`，同一套用户态代码在两边都跑过。

## 4.3 任务模型与动态 DAG

任务（规划书定义 4.1）是交给某个角色的 Agent 去完成的一件事，代码在 `internal/sched/dag.go`：

| 字段 | 含义 |
|---|---|
| `id`、`parent`、`role` | 任务 ID、派生它的任务、由哪种角色执行 |
| `deps` | 依赖的任务，全部 DONE 后才就绪 |
| `program`、`workdir`、`prompt`、`ctx_refs` | 要跑的程序、工作目录、提示和输入的上下文段 |
| `demand` | 五维资源需求（4.5 节） |
| `est`、`rank` | 预计耗时（秒，缺省 1.0）和关键路径长度 |
| `state` | PENDING、READY、RUNNING、DONE、FAILED |
| `enqueued`、`timeout_s` | 入队时刻（老化用）、期限（缺省 10 分钟） |
| `mem_estimated` | 内存需求是按角色历史估出来的（4.5.3 节） |

**动态派生**：Agent 在执行中可以 `POST /v1/tasks` 提交新任务，带上 `parent` 和 `deps`。调度器检查 `deps` 和 `parent` 里的 ID 都已经存在，否则拒绝。新节点只能依赖已有节点，所以图天然无环，不需要另做环检测。依赖都已完成的新任务立刻 READY。

**任务表持久化**：每次状态变化都写 SQLite 的 `tasks` 表；守护进程重启时先恢复任务表、依赖和已占用的资源，再开始准入（3.7.1 节）。

被准入的任务由 `onStart` 回调交给生命周期模块：用任务的 `program` 启动一个 Agent（没写 `program` 时跑 `sleep est`，用于合成负载），记下任务和 Agent 的对应，再起一个协程等它结束。Agent 正常退出就 `Complete`，记下实际耗时和内存峰值；异常退出或超时就 `Fail`，并释放它占的资源。

## 4.4 优先级：关键路径加老化

多 Agent 任务的完成时间由 DAG 的关键路径决定。沿用 HEFT 的“向上秩”衡量一个任务离终点还有多远：

$$\mathrm{rank}(t) = \hat c(t) + \max_{s \in \mathrm{succ}(t)} \mathrm{rank}(s)$$

其中 $\hat c(t)$ 是预计耗时，没有后继的任务 $\mathrm{rank}(t)=\hat c(t)$。秩越大越该先跑。为了防止秩小的任务饿死，就绪队列里的实际优先级再加一项等待时间：

$$p(t) = \mathrm{rank}(t) + \beta\, w(t), \quad \beta = 0.05$$

$w(t)$ 是任务入队后等了多少秒，等 20 秒相当于秩加 1。

**预计耗时按角色估计。** 同一角色每完成一个任务，用实际耗时 $c$ 更新 $\hat c \leftarrow \alpha c + (1-\alpha)\hat c$，$\alpha = 0.3$；第一个样本直接取实测值。估计按角色存进 SQLite 的 `role_estimates` 表，和任务的 DONE 状态在**同一个事务**里写（`PutTaskCompletion`）。**反例**：分两次写时，中间崩溃会出现“任务已完成、估计没更新”或者反过来，重启后同一个样本可能被算两次。实验模式（E1、E8）不读也不写角色估计，保证每轮从同样的起点开始。

**秩怎么算**：每次图有变化（提交、完成、失败）就按拓扑序全图重算一遍，复杂度 $O(V+E)$。规划书建议只从受影响的节点往上重算；一个任务的 DAG 最多几百个节点，全图重算在 E8 的 200 个 Agent 下也不是瓶颈（守护进程 CPU 中位数 18.32%，见 10.10 节），实现简单、不容易错，所以没有做增量。

**验证**：规划书图 4.2 的例子是 Planner（1 秒）之后派生 Coder1（4 秒）→ Tester1（2 秒）、Coder2（1 秒）→ Tester2（1 秒）、Doc（2 秒），两个执行槽。先来先服务把最长的链耽误了，理论上 8 秒；按秩先跑 Coder1，理论上 7 秒。

- 单元测试 `TestRankFig42`、`TestMakespanFig42` 核对秩和总时间；
- 真机 `TestCloseoutFigure42` 用真实的 `sleep` 进程跑同一个 DAG（CPU 容量 2）：FIFO 8.210 秒，关键路径 7.158 秒（12.04 openEuler，`docs/notes/a-line-closeout.md`）。多出的零点一几秒是进程启动和每秒一次准入节拍的开销。

## 4.5 准入控制

### 4.5.1 五维资源向量

优先级决定“谁先”，准入决定“能不能进”。每个任务有需求向量 $\boldsymbol d=(d_{mem}, d_{cpu}, d_{llm}, d_{kv}, d_{vm})$，系统有容量 $\boldsymbol C$ 和已分配 $\boldsymbol A$，任务能进来当且仅当每一维都满足 $A_i + d_i \le C_i$。

容量写在配置文件的 `capacity` 一节（`cmd/tianshud/capacity.go`）：

| 维 | 单位 | 不写时的缺省 |
|---|---|---|
| `mem` | 字节 | 不限（$10^{15}$） |
| `cpu` | 等效核数 | 本机逻辑核数 |
| `llm` | 每秒模型调用数 | 不限 |
| `kv` | token 数 | 不限 |
| `vm` | microVM 个数 | 不限 |

显式写 0 表示这一维的预算为零；负数、NaN、无穷在启动时报错。**为什么五维放在一个向量里**：一个跑 `pytest` 的 Tester 主要吃内存和 CPU，一个长上下文的 Reviewer 主要吃 KV，一个用 L3 沙箱的 Coder 要占一个 microVM。只看一维（比如只看内存），另外几种资源会在别处排起长队，而且排在哪里看不见。

**按现状**：真正参与准入的是 `mem` 和 `cpu`。`llm`、`kv` 在协议和 `Resources` 里都有，但场景脚本没有声明，所以恒为 0；KV 的准入在模型网关里按在途请求的 token 数做（`kv_capacity_tokens`、`kv_ratio`，6.6 节）。调度器和网关在冻结前不对接（12.11 刘金河、12.16 安南定，`docs/decisions.md`）。

### 4.5.2 预留与回填

就绪任务按 $p(t)$ 从大到小排，逐个尝试（算法 4.1，`Sched.Admit`）：

1. 放得下就准入，$\boldsymbol A \leftarrow \boldsymbol A + \boldsymbol d$；
2. 第一个放不下的任务记为 `reserved`；
3. 之后的任务必须**自己放得下，并且放进去以后仍然给 `reserved` 留得下**，才准入（回填）。

**反例**：没有预留时，一个要 4 GB 的大任务前面只要不断有 1 GB 的小任务就绪，它就永远等不到 4 GB 的空档，被小任务流饿死。这是批处理调度里 backfilling 的老问题，测试 `TestReservedBlocksSmallTasks` 专门覆盖。另一条测试 `TestAdmitNeverExceedsCapacity` 检查任何时刻已分配不超过容量。

准入每秒跑一次（守护进程主循环：采样、同步调度类别、PSI 反馈、准入）。准入落盘失败的任务退回 READY，不会出现“库里没记、进程却起了”。

**验证**：真机 `TestCloseoutMemoryAdmission` 提交 20 个各要 2 GiB 的任务、容量配成 8 GiB：最多同时运行 4 个，20 个全部完成，耗时 5.258 秒（12.04 openEuler，`docs/notes/a-line-closeout.md`）。

### 4.5.3 设计决定：角色内存估计只用于准入

调用方常常不知道一个任务要多少内存。规划书的设计是按角色估计内存峰值，并把 `memory.high` 设成估计的 1.2 倍、`memory.max` 设成 2 倍。

实现分成两步做：

- **估计**：任务完成时，从 Agent 的 cgroup 读 `memory.peak`，按角色做和耗时一样的滑动平均。
- **用于准入**：提交任务时内存需求为 0、且这个角色已有样本，就取估计的 2 倍作为准入预算，并给任务标上 `mem_estimated`。**这个估计不写进 Agent 的 `memory.max`**；调用方显式声明的正内存需求照旧既是准入预算、又是 Agent 的内存上限。

12.10 改成这样（!70，起因是 !65 的审查意见）。**为什么不拿估计当硬上限**：同一角色的任务内存差别可能很大（同样是 Tester，有的任务只跑几个单元测试，有的要先编译）。按前面小任务估出来的上限去卡后面的大任务，大任务会被 OOM 杀掉、监督者再重启三次、最后整个任务失败。**准入估少了，后果是多放进来一个任务、内存紧一点，PSI 反馈还能兜底（4.6 节）；硬上限估少了，后果是确定性的 OOM。** 两种错误的代价不对称，所以估计只进软的那一侧。测试：`TestRoleEstimateMemoryOnlyForAdmission`、`TestAgentMemMaxIgnoresEstimate`。

## 4.6 PSI 反馈

准入是“事前”的估计，总会估不准。PSI（压力停顿信息）是“事后”的测量：它直接量“有进程因为等内存而停顿”的时间比例。tianshud 每秒读 `/sys/fs/cgroup/tianshu/memory.pressure` 的 `some avg10`，按三档动作（`internal/sched/psi.go`、`cmd/tianshud/feedback.go`）：

**表 4.2 PSI 三档**

| `some avg10` | 档位 | 动作 |
|---|---|---|
| ≥ 10% | 1 暂停准入 | 不再准入新任务（已在跑的不受影响）；把 WAITING 的 Agent 降到后台类 |
| ≥ 30% | 2 挂起 | 进入这一档时，挑优先级最低的一个 Agent 冻结 |
| < 5% | 0 正常 | 恢复准入；每秒按优先级恢复一个**由反馈环自己挂起**的 Agent；被降级的 Agent 还原原来的 CPU 权重 |
| 5% 到 10% | 保持上一档 | 迟滞带 |

几个设计决定：

- **为什么看 PSI 不看剩余内存**：剩余内存少不代表有压力，可能全是页缓存；PSI 量的是真正的停顿。cgroup v2 每个组都有自己的 `memory.pressure`，天枢只看自己那棵子树，不受机器上别的负载干扰。
- **迟滞**：5% 到 10% 之间保持上一档。**反例**：只用一个 10% 的阈值，压力在 10% 附近抖动时，准入每秒开关一次，刚准入的任务又把压力推上去。
- **边沿触发、一次一个**：挂起只在“进入挂起档”那一刻做一次，恢复每秒只恢复一个。**反例**：电平触发时，压力在 30% 以上的每一秒都会再挂起一个，几秒内把所有 Agent 都冻住；一次恢复全部，压力会马上再冲上去。
- **只恢复自己挂起的**：用户用 `tsctl suspend` 挂起的 Agent，压力回落时不会被反馈环擅自解冻（`TestFeedbackResumeOnRecover`）。
- **降级要还原**：WAITING 的 Agent 被降到后台类后，一旦离开 WAITING 或压力回落，就按它 ACB 里的 `cpu_weight` 还原（`TestWakeRestoresQuotaWeight`）。

**真机验证**：`TestCloseoutRealPSI` 在专用 cgroup 里用 `stress-ng` 施压，`some avg10` 峰值 41.24%；21:41:24 挂起 Agent，同时测试任务没有被准入；21:41:46 压力回落后 Agent 恢复、测试任务被准入，全程 28.051 秒（12.04 openEuler，内核 `6.18.48-schedx2`，`docs/notes/a-line-closeout.md`）。

**踩过的坑**：这台机器的内核配置是 `CONFIG_PSI=y` 加 `CONFIG_PSI_DEFAULT_DISABLED=y`，不在启动参数里加 `psi=1`，压力文件根本不出现。tianshud 读不到压力文件时跳过反馈、不报错（`TestFeedbackNoPressureFile`），所以这种情况不会让守护进程起不来，但 PSI 反馈也就悄悄失效了。部署文档要写明检查 `/proc/pressure/memory`。

**局限：“优先级最低的 Agent”目前选不出区别。** 反馈环按 ACB 的 `priority` 字段挑挂起对象和恢复顺序，但全仓没有一处给这个字段赋值（调度器算出的 $p(t)$ 在任务上，没有回填到 ACB），实际挂起的是列表里第一个非终态的 Agent。模型网关排队用的是请求体里的 `priority`（`gateway/router.go`），和 ACB 无关。准入时回填是个小改，但要动调度器和生命周期之间的交互，冻结后不做（12.11 刘金河、12.16 安南定）。

## 4.7 落到内核：Enforcer

### 4.7.1 接口和类别

用户态的决定最后都变成“某个 cgroup 属于哪一类”：关键、普通、后台（代码 4.1，`internal/sched/enforcer.go`）：

```go
type Enforcer interface {
    SetClass(cgroupPath string, c Class) error // 0 关键、1 普通、2 后台
    Forget(cgroupPath string) error           // cgroup 删除前清理内核里的映射
    Name() string                             // 写进日志和实验记录
}
```

有三个实现：`ScxEnforcer`（路线二，sched_ext）、`CgroupEnforcer`（路线三，`cpu.weight`）、`NoopEnforcer`（不需要 root 的开发和测试）。配置项 `enforcer` 选择用哪个。

守护进程每秒同步一次类别（`syncClasses`）：新出现的 Agent 按它的 `cpu_weight` 折算类别（≥ 500 为关键，1 到 50 为后台，其余普通），每个 Agent 只写一次；Agent 退出后摘掉表项。PSI 反馈把 WAITING 的 Agent 降成后台后，同步不会把它改回去，还原由反馈环负责（4.6 节）。

**关键路径到类别的映射只要 `enforcer: sched_ext` 就接上**，不看配置里有没有 `experiment` 一节：`syncClasses` 由执行器决定。开发配置 `configs/dev.yaml` 缺省就是 `sched_ext`；`configs/m1.yaml` 是 `noop`，`noop`、`cgroup` 两种执行器下不接，任务启动的 Agent 用缺省权重 100，关键路径只影响准入顺序。接上时按 `experimentWeight`：剩余路径比本任务长（$\mathrm{rank}(t) > \hat c(t)$，即后面还有后继）的任务权重 800、进关键队列，叶子任务留在普通队列。用户也可以在 `POST /v1/agents` 的 `quota.cpu_weight` 里显式指定（12.11 刘金河确认）。

### 4.7.2 路线二：sched_ext 策略

比赛机器采用路线二：openEuler 26.09 用户态，加上基于 openEuler 源码自行构建的 `6.18.48-schedx2` 内核（发行版内核没开 `CONFIG_SCHED_CLASS_EXT`，`docs/decisions.md` 内核路线条）。策略在 `bpf/sched_tianshu.bpf.c`：

- **三个调度队列**：关键、普通、后台，派发时按这个顺序取；
- **查表定类**：任务属于哪个队列，由它所在 cgroup 的 ID（就是 cgroup 目录的 inode 号）查 `cg_class` 表决定。表由 tianshud 维护，Agent 进入关键路径、开始等待、被降级时，改一个表项就行，不用重新加载策略；
- **时间片**：关键 5 毫秒（响应快），普通和后台 20 毫秒；
- **防饿死**：每派发 `bg_every`（缺省 8）次，先从后台队列取一次；
- **兜底**：表里查不到的进程（sshd、tianshud 自己、系统服务）按普通处理，策略出问题时系统不会失去响应；策略出错或卡住时，sched_ext 的看门狗把它摘掉，内核自动切回默认调度器。

加载器 `bpf/scx_tianshu.c` 用 libbpf 骨架加载策略，把 `cg_class` 和两张统计表（三类入队次数 `nr_enq`、派发总次数 `nr_dispatch`）钉到 `/sys/fs/bpf/tianshu/` 下，然后挂着不退出；退出时 struct_ops 链接销毁，内核切回默认调度器。tianshud 只打开钉住的表读写，不碰 struct_ops 的加载细节。

和规划书代码 4.3 有四处差异（不实现 `select_cpu`、自己声明 kfunc 原型、用老的 `.struct_ops` 段、Go 侧直接调 `bpf(2)`），都是内核和工具链版本导致的，三队列语义不变，逐条见明细。

**启动时的检测与回退**：选了 `enforcer: sched_ext` 时，tianshud 先检查 `/sys/kernel/sched_ext/root/ops` 是不是 `tianshu`。没加载就告警并回退到 `cpu.weight`；加载了就先清空 `cg_class` 里上次遗留的表项，再由同步逻辑给当前存活的 Agent 重填，清空失败也回退。日志和实验记录写的是**实际**使用的执行器，E1 只把真正启用了天枢策略的运行算进 sched_ext 组。

**退出清理按 inode**：Agent 退出后 cgroup 目录常常已经被删，按路径 `stat` 不到 inode。同步逻辑在写入类别时就记下 inode，摘表项时直接按它删（`TestSyncClassesForgetsByInodeWithoutDir`）。**反例**：按路径删会失败，表项残留；inode 号以后被新的 cgroup 复用时，新 Agent 会莫名其妙地进了关键队列。

**真机验证**（2026-12-03，`docs/notes/2026-12-04-第3周scx.md`）：`/sys/kernel/sched_ext/state` 为 `enabled`、`root/ops` 为 `tianshu`；手写表项确认“目录 inode 就是内核 cgroup ID”；三个 Agent（权重 800/100/10）在表里分别写出类别 0/1/2；Agent 退出后表项被清除。

### 4.7.3 路线三：cpu.weight

没有 sched_ext 的机器（包括我们的 openEuler 24.03 虚拟机，原版 6.6 内核）用 `CgroupEnforcer`：把类别翻译成 `cpu.weight`，关键 800、普通 100、后台 10（规划书示例值）。超出 1..10000 或未知类别报错；`Forget` 什么都不做，权重随 cgroup 目录一起消失。

### 4.7.4 两条路线的 CPU 竞争对照

规划书验收标准：同时跑一个关键 Agent 和十个后台 Agent 的 CPU 密集任务，绑在同一个核上，关键 Agent 的完成时间要明显短于默认情况。

**表 4.3 单核 CPU 竞争（关键任务的完成时间）**

| 配置 | 机器 | 关键任务完成时间 | 相对默认 | 出处 |
|---|---|---|---|---|
| 默认调度器（权重都是 100） | 物理机 `6.18.48-schedx2` | 4.4488 s | — | 同一台机器三档各五次，取中位数，12.11 刘金河（#13） |
| 路线二 sched_ext | 同上 | 1.6220 s | 2.74× | 同上 |
| 路线三 `cpu.weight` 800/10 | 同上 | 462.3 ms | 9.62× | 同上 |
| 路线三 `cpu.weight` 800/10 | openEuler 24.03 虚拟机（6.6 内核） | 0.46 s（默认 4.41 s） | 9.6× | `TestCloseoutCPUWeight` 三轮中位数，12.10 |

测试里关键进程要用 0.4 秒 CPU，十个后台进程各要 5 秒，都用 `taskset` 绑在同一个核上。默认调度下 11 个进程平分一个核，关键进程拿到 1/11，$0.4 \times 11 = 4.4$ 秒，和实测一致。`cpu.weight` 一组的权重是 800 对 $10 \times 10$，关键进程应拿到 $800/900 \approx 89\%$，估算 0.45 秒，和实测 0.46 秒一致，已接近“0.4 秒 CPU 加调度开销”的下限。12.13 功能冻结检查在同一台机器上单次复测，sched_ext 1.672 s、`cpu.weight` 461.0 ms，和五次中位数一致。

**两条路线机制不同，不构成“谁更快”。** sched_ext 按类别给时间片：关键队列片长 5 毫秒、后台 20 毫秒，`bg_every=8` 只控制“每 8 次派发先取一个后台”，不改片长。11 个进程争一个核时，关键进程实际约拿到五分之一的 CPU，所以快了 2.7 倍而不是 8 倍，这符合设计（12.11 刘金河分析）。`cpu.weight` 按权重比例分 CPU 时间，800:10 让关键进程拿到约 8/9。前者在不改权重的前提下给关键任务更短的响应，后者给关键任务更大的份额，两者互补。

## 4.8 E1：调度在多 Agent 负载上的效果

完整设置、表格和分析在第 10 章 10.5 节（逐种子的数据见 `docs/notes/w4-e1-e8.md`、`docs/notes/a-line-closeout.md`）。和调度有关的结论有三条：

1. **低内存下，准入以等待换来不 OOM。** 50 个 Agent、512 MiB 时，FIFO 和关键路径都有 OOM 击杀（!62 的 80 轮里各 9 次），加准入和 PSI 后降为 0，代价是总完成时间约变为 4 倍（约 90 秒到约 353 秒），多出来的几乎都是排队时间。
2. **内存充足时，准入几乎不花代价**：2048 MiB 档关键路径 88.58 秒、准入 92.73 秒，都没有 OOM。
3. **sched_ext 在这个负载上没有可测的增量**（两组中位数差 0.05 秒以内）。瓶颈不在 CPU：模拟模型让 Agent 大部分时间在等回复（模型调用中位约 2.49 秒，工具执行中位约 148 毫秒），sched_ext 的效果要看 4.7.4 节 CPU 饱和的单核对照。关键路径排序对总时间的影响也在噪声以内：不开准入时就绪任务大多能马上启动，排序只在“就绪任务多于能同时准入的数量”时才起作用。

## 4.9 LLM 生成调度策略

指导老师提的“eBPF 插件可以由 LLM 写”来自 SchedCP：让 LLM 分析负载、生成 sched_ext 策略、验证后部署。SchedCP 也报告了直接让 LLM 写一个 FIFO 调度器三次只成功一次。所以**生成本身不是重点，验证闭环才是**（规划书 4.9 节）。实现在 `tools/scx_policy.py`。

```mermaid
flowchart LR
    R[一句话需求] --> G[LLM 生成<br/>三个整数]
    G --> V{取值范围<br/>校验}
    V -- 不合格 --> G
    V --> B[实例化固定模板<br/>编译、加载]
    B -- 编译或加载诊断 --> G
    B --> M[同种子同负载<br/>基线与候选各跑一次]
    M --> C{两项都下降<br/>且无 OOM、重启、超时}
    C -- 否，附指标 --> G
    C -- 是 --> P[切换上线<br/>失败时恢复基线]
```

**图 4.2 LLM 生成调度策略的闭环。** 诊断和未通过的指标原样喂回给下一次生成，缺省最多三次。

**设计决定：LLM 只产生三个整数，不写代码**：关键队列时间片（1 到 20 毫秒）、普通与后台时间片（1 到 50 毫秒）、后台优先派发间隔（1 到 32），代入固定的策略模板编译加载，队列编号和 `cg_class` 的格式不变，tianshud 一行不用改。收得这么窄，是因为让 LLM 自由改 `enqueue`、`dispatch` 失败率高，改坏了表格式验证器也查不出来；代价是能表达的策略有限。候选和基线在同一种子、同一负载上各跑一次，**总完成时间和 Agent 完成延迟 P95 都下降**、且没有 OOM、重启和超时，才算通过；加 `--promote` 时切换上线，失败时恢复基线。12.04 在 `6.18.48-schedx2` 上走通：`selftest-switch` 的切换、回退、清理三项都通过；`pipeline --promote` 把后台派发间隔从 8 调成 4，总完成时间 4.73 → 4.70 秒、P95 1412 → 1397 毫秒后上线。**这只证明闭环能走通**：模型是按剧本回答的模拟服务，差距不到 1%，单种子（细节见明细）。

## 4.10 接口和配置

任务接口（`POST /v1/tasks` 等）见 `docs/api.md`；配置项 `capacity`、`enforcer`、`experiment` 的写法见 `configs/dev.yaml` 的注释，一览见明细。

## 4.11 局限性

- **关键路径只在 `enforcer: sched_ext` 下影响 CPU 类别**，`noop`、`cgroup` 执行器下只影响准入顺序（4.7.1 节）。
- **ACB 的 `priority` 没有回填**，PSI 挑挂起对象、网关排队都看不到真正的优先级（4.6 节）。
- **五维里 `llm`、`kv`、`vm` 三维还没有调用方声明需求**，KV 准入在网关里另做（4.5.1 节）。
- **挂起只冻结进程**：规划书设想 microVM 里的 Agent 打快照、释放内存；现在 Agent 本身都是宿主进程，L3 只用于工具调用（第 5 章），冻结不释放内存，只是停止它继续申请。
- **sched_ext 的增量收益没有在多 Agent 负载上测出来**（4.8 节），只在单核 CPU 竞争上测到（同一台机器三档各五次，4.7.4 节）。E1 也没有在“并发受限、就绪任务多于槽位”的 DAG 上做排序对照，关键路径排序的收益只在图 4.2 的小例子上验证过。
- **策略的调度队列是全局的**：三个队列不分 CPU，派发计数也是全局一个。只在 8 逻辑核的机器上测过，核数多时全局队列的开销没有测。
- **LLM 生成策略只调三个参数**，闭环只在模拟模型、单种子上走通过，没有用真模型、多种子跑过完整流水线（4.9 节）。
- **单机**：调度器只管一台机器的资源。

## 4.12 本章小结

- 多 Agent 争五种资源，内存是最常见的瓶颈；调度分两级，用户态决定谁先、谁能进来，内核按三类执行，两级之间只隔一个 `Enforcer` 接口。
- 优先级是关键路径秩加老化，按角色学习耗时；准入按五维向量、带预留和回填，防止大任务饿死。
- 角色内存估计只用于准入、不当硬上限：估少了的代价是多放进一个任务，而不是确定的 OOM。
- PSI 反馈带迟滞和边沿触发，压力大时暂停准入、降级等待者、挂起一个 Agent，回落后逐个恢复。
- 内核侧有 sched_ext 三级队列和 `cpu.weight` 两条路线，单核竞争下都让关键任务明显变快；E1 上起作用的是内存准入（512 MiB、50 个 Agent 时 OOM 9 次降到 0），sched_ext 在该负载上没有可测的增量，原因是瓶颈不在 CPU。
- LLM 生成策略只产生三个整数，靠固定模板、性能门槛和自动回退保证安全，闭环已经走通。
