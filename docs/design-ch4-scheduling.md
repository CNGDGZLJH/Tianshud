# 第 4 章 资源感知调度

> 初稿由安南代写（12.10），依据仓库代码和验收记录，待刘金河审改。
> 对应评分：设计创新、性能优化。对应赛题要求第一条：“实现面向多智能体的任务调度机制，支持任务依赖、动态生成任务及资源感知调度策略”。
> 代码：`internal/sched`（DAG、优先级、准入、PSI、Enforcer）、`bpf/sched_tianshu.bpf.c` 与 `bpf/scx_tianshu.c`（sched_ext 策略与加载器）、`cmd/tianshud/feedback.go`（反馈环）、`cmd/tianshud/capacity.go`（容量配置）、`tools/scx_policy.py`（LLM 生成策略）。模型网关的调度归第 6 章（6.6 节）。
> 记录：`docs/notes/w2-sched-bus.md`、`docs/notes/2026-12-04-第3周scx.md`、`docs/notes/a-line-closeout.md`、`docs/notes/w4-e1-e8.md`；内核路线见 `docs/decisions.md` 2026-12-03 条。实验数字以第 10 章为准。
> 标【待负责人确认】的是代码和规划书不一致、需要刘金河说明取舍的地方。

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

规划书引用的 AgentCgroup 测量（144 个软件工程任务）给了两条结论：工具调用占端到端延迟的 56% 到 74%；瓶颈主要是内存而不是 CPU。所以天枢的调度把**内存放在第一位**，CPU 的分级是第二位的。第 10 章 E1 的结果也是这样：低内存档上起作用的是内存准入，sched_ext 在那个负载上没有可测的增量（4.8 节）。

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
    C -. memory.pressure .-> F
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

【待负责人确认】五维里实际起作用的主要是 `mem` 和 `cpu`。`llm`、`kv` 两维要调用方在任务里声明需求，场景脚本目前都没有写；KV 的准入实际在模型网关里按在途请求的 token 数做（6.6 节）。两者怎么对接，`docs/decisions.md` 2026-12-03 网关条写的是“还要三人定”。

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

【待负责人确认】**“优先级最低的 Agent”目前选不出区别。** 反馈环按 ACB 的 `priority` 字段挑挂起对象和恢复顺序，但这个字段现在没有人写（调度器算出的 $p(t)$ 在任务上，没有回填到 Agent 的 ACB），所有 Agent 都是 0，实际挂起的是列表里第一个可挂起的 Agent。要么在准入时把任务的优先级写进 ACB，要么在文档里写成局限。模型网关按同一个字段排队（6.6 节），也受影响。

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

【待负责人确认】**关键路径到类别的映射目前只在实验模式里接上。** 普通运行时，任务启动的 Agent 用缺省权重 100，都是普通类，关键路径只影响准入顺序；只有 E1 的 sched_ext 组（实验配置加 `enforcer: sched_ext`）用 `experimentWeight`：剩余路径比本任务长（$\mathrm{rank}(t) > \hat c(t)$，即后面还有后继）的任务权重 800、进关键队列，叶子任务留在普通队列。用户也可以在 `POST /v1/agents` 的 `quota.cpu_weight` 里显式指定。是否在 12.13 前把 `experimentWeight` 的规则推广到普通运行，请负责人定。

### 4.7.2 路线二：sched_ext 策略

比赛机器采用路线二：openEuler 26.09 用户态，加上基于 openEuler 源码自行构建的 `6.18.48-schedx2` 内核（发行版内核没开 `CONFIG_SCHED_CLASS_EXT`，`docs/decisions.md` 内核路线条）。策略在 `bpf/sched_tianshu.bpf.c`：

- **三个调度队列**：关键、普通、后台，派发时按这个顺序取；
- **查表定类**：任务属于哪个队列，由它所在 cgroup 的 ID（就是 cgroup 目录的 inode 号）查 `cg_class` 表决定。表由 tianshud 维护，Agent 进入关键路径、开始等待、被降级时，改一个表项就行，不用重新加载策略；
- **时间片**：关键 5 毫秒（响应快），普通和后台 20 毫秒；
- **防饿死**：每派发 `bg_every`（缺省 8）次，先从后台队列取一次；
- **兜底**：表里查不到的进程（sshd、tianshud 自己、系统服务）按普通处理，策略出问题时系统不会失去响应；策略出错或卡住时，sched_ext 的看门狗把它摘掉，内核自动切回默认调度器。

加载器 `bpf/scx_tianshu.c` 用 libbpf 骨架加载策略，把 `cg_class` 和两张统计表（三类入队次数 `nr_enq`、派发总次数 `nr_dispatch`）钉到 `/sys/fs/bpf/tianshu/` 下，然后挂着不退出；退出时 struct_ops 链接销毁，内核切回默认调度器。tianshud 只打开钉住的表读写，不碰 struct_ops 的加载细节。

**和规划书代码 4.3 的差异**（都是内核和工具链版本导致的，`docs/notes/2026-12-04-第3周scx.md`）：

| 差异 | 原因 | 影响 |
|---|---|---|
| 不实现 `select_cpu` | `scx_bpf_select_cpu_dfl` 在 6.18 已删除 | 唤醒时选 CPU 交回内核默认逻辑，“关键任务碰到空闲核直接上”这一条没有了；三队列语义不变 |
| 自己声明 kfunc 原型 | 本机 bpftool 7.2 生成的 `vmlinux.h` 不带 `scx_bpf_*` | 签名逐个对过本机内核源码 |
| 用老的 `.struct_ops` 段 | 本机 libbpf 1.2.2 不认 `.struct_ops.link` | 加载器用 `bpf_map__attach_struct_ops()` 挂 |
| Go 侧直接调 `bpf(2)` | 规划书用 cilium/ebpf；仓库约定 Go 依赖尽量少（`docs/decisions.md` 11-18） | 只需打开、更新、删除钉住的表，`golang.org/x/sys/unix` 够用 |

**启动时的检测与回退**：选了 `enforcer: sched_ext` 时，tianshud 先检查 `/sys/kernel/sched_ext/root/ops` 是不是 `tianshu`。没加载就告警并回退到 `cpu.weight`；加载了就先清空 `cg_class` 里上次遗留的表项，再由同步逻辑给当前存活的 Agent 重填，清空失败也回退。日志和实验记录写的是**实际**使用的执行器，E1 只把真正启用了天枢策略的运行算进 sched_ext 组。

**退出清理按 inode**：Agent 退出后 cgroup 目录常常已经被删，按路径 `stat` 不到 inode。同步逻辑在写入类别时就记下 inode，摘表项时直接按它删（`TestSyncClassesForgetsByInodeWithoutDir`）。**反例**：按路径删会失败，表项残留；inode 号以后被新的 cgroup 复用时，新 Agent 会莫名其妙地进了关键队列。

**真机验证**（2026-12-03，`docs/notes/2026-12-04-第3周scx.md`）：`/sys/kernel/sched_ext/state` 为 `enabled`、`root/ops` 为 `tianshu`；手写表项确认“目录 inode 就是内核 cgroup ID”；三个 Agent（权重 800/100/10）在表里分别写出类别 0/1/2；Agent 退出后表项被清除。

### 4.7.3 路线三：cpu.weight

没有 sched_ext 的机器（包括我们的 openEuler 24.03 虚拟机，原版 6.6 内核）用 `CgroupEnforcer`：把类别翻译成 `cpu.weight`，关键 800、普通 100、后台 10（规划书示例值）。超出 1..10000 或未知类别报错；`Forget` 什么都不做，权重随 cgroup 目录一起消失。

### 4.7.4 两条路线的 CPU 竞争对照

规划书验收标准：同时跑一个关键 Agent 和十个后台 Agent 的 CPU 密集任务，绑在同一个核上，关键 Agent 的完成时间要明显短于默认情况。

**表 4.3 单核 CPU 竞争（关键任务的完成时间）**

| 路线 | 机器 | 对照 | 天枢 | 次数 | 出处 |
|---|---|---|---|---|---|
| 二：sched_ext | openEuler 26.09，`6.18.48-schedx2` | 默认调度器 4.436 s | 1.901 s | 单次 | `TestCloseoutCPUCompetition`，12.04 |
| 三：`cpu.weight` 800/10 | openEuler 24.03 虚拟机 | 全部权重 100：4.41 s | 0.46 s | 三轮中位数 | `TestCloseoutCPUWeight`，12.10 |

测试里关键进程要用 0.4 秒 CPU，十个后台进程各要 5 秒，都用 `taskset` 绑在同一个核上。对照组 4.41 秒和平均分配的估算一致：11 个进程平分一个核，关键进程拿到 1/11，$0.4 \times 11 = 4.4$ 秒。`cpu.weight` 一组的权重是 800 对 $10 \times 10$，关键进程应拿到 $800/900 \approx 89\%$，估算 0.45 秒，和实测 0.46 秒一致。

两条路线都让关键任务明显变快。**不能据此比较哪条路线更好**：两次不在同一台机器、同一轮测，sched_ext 那次只有一次（`docs/notes/2026-12-13-功能冻结检查.md`）。sched_ext 的 1.901 秒对应关键进程约拿到五分之一的 CPU，比按“每 8 次派发照顾一次后台”估出的份额低，原因还没有分析【待负责人确认】。【待补：同一台机器上三档（默认、sched_ext、cpu.weight）各五次的对照。】

## 4.8 E1：调度在多 Agent 负载上的效果

完整设置和数据在第 10 章 10.5 节，这里只摘调度相关的结论。

- **设置**：场景三合成负载，模拟模型服务；10、50 个 Agent，实验 cgroup 内存硬上限 512、2048 MiB；四档策略：FIFO、关键路径、关键路径加内存准入和 PSI、再加 sched_ext；每档五个种子，单轮期限 600 秒。openEuler 26.09 物理机，`6.18.48-schedx2`，i7-8550U（8 逻辑核）、14.9 GiB，CPU 频率策略 performance（`docs/notes/w4-e1-e8.md`）。

**表 4.4 E1 的 50 个 Agent、512 MiB 档**

| 策略 | 总完成时间中位数（秒） | OOM 击杀 | 出处 |
|---|---|---|---|
| FIFO | 89.97 | 9 次 / 5 轮 | !62 的 80 轮 |
| 关键路径 | 90.55 | 9 次 / 5 轮 | 同上 |
| 加准入与 PSI | 352.86 | 0 | 同上 |
| 再加 sched_ext | 352.81 | 0 | 同上 |
| FIFO | 96.08 | 13 次 OOM 或重启 / 4 轮 | 12.08 补测，种子 2–5 |
| 关键路径 | 88.44 | 7 次 OOM 或重启 / 4 轮 | 同上 |
| 加准入与 PSI | 353.84 | 0 | 同上 |
| 再加 sched_ext | 353.85 | 0 | 同上 |

补测数字出自 `docs/notes/a-line-closeout.md`「2026-12-08 E1 分段补测结果」，总完成时间是五个种子合并后的中位数，OOM 一列只统计种子 2–5（种子 1 来自更早的恢复批次，缺 OOM 字段，没有填零）。

**分析**：

1. **低内存下，准入以等待换来不 OOM。** 512 MiB 装不下 50 个 Agent 同时跑，FIFO 和关键路径都会把它们一起放进来，内核随即 OOM 杀进程、监督者再重启。准入把并发压到装得下的程度，OOM 降为 0，代价是总时间变成约 4 倍。各轮排队时间中位数从约 45 秒（FIFO、关键路径）升到约 171 秒（准入、sched_ext）（跨种子中位数，`docs/notes/a-line-closeout.md`）：多出来的时间几乎都花在排队上。所有故障最终都被监督者恢复，所以 FIFO 组任务也都完成了；“64 次运行失败 0 次”不能说成“零 OOM”。
2. **内存充足时，准入几乎不花代价。** 2048 MiB 档关键路径 88.58 秒、准入 92.73 秒，两组都没有 OOM（`docs/notes/w4-e1-e8.md`）。
3. **sched_ext 在这个负载上没有可测的增量。** 准入组和 sched_ext 组的中位数只差 0.05 秒以内。我们的解释是瓶颈不在 CPU：模拟模型服务让 Agent 大部分时间在等回复（模型调用中位约 2.49 秒，工具执行中位约 148 毫秒，`docs/notes/a-line-closeout.md`），8 个核上同时要 CPU 的进程不多，三级队列没有可排的东西。sched_ext 的效果要在 CPU 真正饱和的负载上看，即 4.7.4 节的单核对照。
4. **关键路径排序对总时间的影响在噪声以内**（!62 中位数 FIFO 89.97 对关键路径 90.55，补测 96.08 对 88.44）。E1 负载是六层的 DAG（`scenarios/synth/README.md` 的 `e1` 预设），但排序只在“就绪任务多于能同时准入的数量”时才起作用；这两组不开内存准入，就绪任务大多能马上启动，排序没有可发挥的余地，图 4.2 那种“两个槽、长链被耽误”的结构才显出差别【待负责人确认 E1 各组的 CPU 容量和任务 CPU 需求】。【待补：在并发受限的 DAG 上做一组对照。】

**这些结论的边界**：一台机器、一种合成 DAG、模拟模型服务；每组五个种子，尾部估计只描述样本离散程度。种子 1 的元数据缺 OOM 和实际执行器字段，补测批次的 `git_commit` 为空，不能宣称全部来自同一个已验证的提交（`docs/notes/a-line-closeout.md` 已如实记录）。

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

**设计决定：LLM 只产生三个整数，不写代码。** 模型根据自然语言需求返回一个 JSON 对象，只有三个字段：关键队列时间片（1 到 20 毫秒）、普通与后台时间片（1 到 50 毫秒）、后台优先派发间隔（1 到 32）。类型必须是整数、在范围内，否则直接拒绝。合格的参数代入固定的策略模板，生成 `.bpf.c`、编译、生成骨架和加载器，三个队列编号和 `cg_class` 的键值格式不变，tianshud 一行不用改。**为什么收得这么窄**：让 LLM 自由改 `enqueue`、`dispatch` 的逻辑（规划书原来的设想），失败率高（SchedCP 的观察），而且一旦改坏了表格式，tianshud 写的类别就全错了，这种错误验证器查不出来。三个整数的空间小，但每个候选都一定能编译、一定兼容，闭环里花的时间都在“比性能”上而不是“修编译错误”上。代价是能表达的策略很有限，比如做不出“按 Agent 角色分别给时间片”。

**比较的门槛**：基线和候选在同一个种子、同一个负载（负载指纹相同）上各跑一次，每次任务期限 60 秒。两组都完成、都没有 OOM、重启和超时，并且候选的**总完成时间和 Agent 完成延迟 P95 都下降**，才标 `recommended=true`。P95 按每个 Agent 从首次就绪到正常退出计算。

**切换和回退**：加 `--promote` 时，通过比较后卸载基线、挂载候选；中间由内核默认调度器接管。候选挂载失败或被内核摘除时恢复基线；前台命令退出时卸载它托管的策略。

**验证**（12.04 openEuler 26.09、`6.18.48-schedx2`，`docs/notes/2026-12-04-第3周scx.md`）：

- `selftest-switch`：基线 `bg_every=8` 挂载，切到候选 `bg_every=4`，停掉候选后基线以 `bg_every=8` 重新挂载，输出 `switch=pass`、`rollback=pass`、`cleanup=pass`。
- `pipeline --promote`，模拟模型、种子 1：候选把后台派发间隔从 8 调成 4，总完成时间 4.73 → 4.70 秒，P95 1412.404 → 1397.317 毫秒，两组各完成 10/10、OOM 重启超时都为 0，输出 `recommended=true` 后挂载候选。此前同负载下另一个固定候选没有同时改善两项指标，被门槛拒绝。

**这只证明闭环能走通**，不证明 LLM 能找到更好的策略：模型是按剧本回答的模拟服务，差距不到 1%，单种子。稳定的性能收益要多种子重复测量。【待补：用真模型、多种子跑一次完整流水线。】

## 4.10 接口和配置

| 接口或配置 | 作用 |
|---|---|
| `POST /v1/tasks` | 提交任务：`deps`、`parent`、`demand`、`est`、`program`、`workdir`、`timeout_s` |
| `GET /v1/tasks`、`GET /v1/tasks/{id}` | 查看任务状态、秩、对应的 Agent（`tsctl tasks`） |
| `POST /v1/tasks/{id}/complete` | 由外部标记任务完成，带实际耗时和内存峰值（更新角色估计） |
| 配置 `capacity` | 五维容量（4.5.1 节） |
| 配置 `enforcer` | `sched_ext`、`cgroup` 或 `noop` |
| 配置 `experiment` | E1、E8 用：独立的实验 cgroup、内存硬上限、`order: fifo` 或 `critical_path`、是否开准入 |
| `make scx`、`bin/scx_tianshu` | 编译和加载 sched_ext 策略 |
| `tools/scx_policy.py` | `pipeline`（生成、编译、比较、可选上线）、`selftest-switch` |

## 4.11 局限性

- **关键路径只在实验模式里影响 CPU 类别**，普通运行时只影响准入顺序（4.7.1 节）。
- **ACB 的 `priority` 没有回填**，PSI 挑挂起对象、网关排队都看不到真正的优先级（4.6 节）。
- **五维里 `llm`、`kv`、`vm` 三维还没有调用方声明需求**，KV 准入在网关里另做（4.5.1 节）。
- **挂起只冻结进程**：规划书设想 microVM 里的 Agent 打快照、释放内存；现在 Agent 本身都是宿主进程，L3 只用于工具调用（第 5 章），冻结不释放内存，只是停止它继续申请。
- **sched_ext 的增量收益没有在多 Agent 负载上测出来**（4.8 节），单核对照只有一次，两条路线没有同机对照（4.7.4 节）。
- **策略的调度队列是全局的**：三个队列不分 CPU，派发计数也是全局一个。只在 8 逻辑核的机器上测过，核数多时全局队列的开销没有测。
- **LLM 生成策略只调三个参数**，闭环只在模拟模型、单种子上走通过（4.9 节）。
- **单机**：调度器只管一台机器的资源。

## 4.12 本章小结

- 多 Agent 争五种资源，内存是最常见的瓶颈；调度分两级，用户态决定谁先、谁能进来，内核按三类执行，两级之间只隔一个 `Enforcer` 接口。
- 优先级是关键路径秩加老化，按角色学习耗时；准入按五维向量、带预留和回填，防止大任务饿死。
- 角色内存估计只用于准入、不当硬上限：估少了的代价是多放进一个任务，而不是确定的 OOM。
- PSI 反馈带迟滞和边沿触发，压力大时暂停准入、降级等待者、挂起一个 Agent，回落后逐个恢复。
- 内核侧有 sched_ext 三级队列和 `cpu.weight` 两条路线，单核竞争下都让关键任务明显变快；E1 上起作用的是内存准入（512 MiB、50 个 Agent 时 OOM 9 次降到 0），sched_ext 在该负载上没有可测的增量，原因是瓶颈不在 CPU。
- LLM 生成策略只产生三个整数，靠固定模板、性能门槛和自动回退保证安全，闭环已经走通。
