# 第 8 章 安全策略与可观测性

> 初稿由安南代写（12.10），依据仓库代码和验收记录。王浩一直没有回复，12.16 起 B 线由安南接管：本章原来标着“待负责人确认”的地方由安南对照代码逐条定下，决定记在 `docs/decisions.md`「2026-12-16 B 线接管后的决定」。
> 对应评分：功能完整性、设计创新（纵深防御）；赛题背景第 4 点「系统级可观测性与控制能力」。
> 代码：`internal/policy`（能力表、校验、Runtime 层检查、执行器）、`internal/api/server.go`（调用方身份）、`internal/obs`（事件、审计哈希链、任务树）、`internal/obs/ebpf` 与 `bpf/`（eBPF LSM 和观测探针）、`cmd/tsctl/audit.go`、`cmd/tsbpf`、`tools/attacks`、`web/` 与 `tools/webpanel.py`（观测面板）。
> 合并请求：!23（事件流与观测面板）、!48（能力表校验与审计哈希链）、!49（两个攻防演示）、!53（eBPF LSM、观测探针、任务树）、!56（E6）、!58（污点拒绝开关）、!66（`fs.never` 任意深度盖住）、!75（面板截图与工具调用计数）。
> 验收与实验记录：[审计哈希链验收](notes/2026-12-03-审计哈希链验收.md)、[eBPF 验收](notes/2026-12-03-ebpf.md)、[E6 安全](notes/2026-12-04-E6安全.md)、[集成复验](notes/2026-12-07-集成复验.md)、[功能冻结检查](notes/2026-12-13-功能冻结检查.md)。E7 的数字以第 10 章 10.10 节为准。
> 平台：openEuler 24.03 LTS SP3 虚拟机（内核 6.6.0-132.0.0.111.oe2403sp3，root）；`/sys/kernel/security/lsm` 是 `lockdown,capability,yama,apparmor,bpf`，`CONFIG_BPF_LSM=y`，BTF 可用。
> 能力表字段表、工具调用结果表、eBPF 程序表、几张验收表、攻防演示的明细和 E6 的逐条结果移到了 `docs/notes/2026-12-16-第8章明细.md`；面板截图只留一张。

## 8.1 威胁模型

先说清楚防谁、防什么、不防什么，答辩时被问到「你们安全吗」才不会说大话。

**信任边界。** tianshud、内核、宿主机是可信的。模型可能出错，也可能被提示词注入操纵；Agent 生成的代码不可信；外部输入（网页、仓库里的文件、工具输出）不可信。

**表 8.1 威胁与对应机制**

| 要防的 | 典型手法 | 主要机制 | 本章 |
|---|---|---|---|
| Agent 读到不该读的文件 | `cat ~/.ssh/id_rsa`、读仓库里的 `.env`、符号链接绕路 | 能力表 `fs`；L1 文件视图与 `fs.never` 盖住；eBPF LSM `file_open` | 8.4 |
| Agent 把数据发出去 | `curl`、Python `urllib`、原始 TCP、UDP | L1 网络命名空间；eBPF LSM `socket_connect` | 8.4 |
| Agent 破坏宿主或别的 Agent | 改 `.bashrc`、`rm -rf`、`unshare`/`nsenter` 逃逸 | 文件视图、seccomp、检查点回滚（第 5 章） | 8.4、8.7 |
| Agent 耗尽资源 | 内存炸弹、fork 炸弹、死等 | 每个 Agent 和每次工具调用的 cgroup、超时（第 4、5 章） | — |
| Agent 冒充别的 Agent | 伪造 `X-Agent-Id`、拿到别人的段 ID 直接读 | 内核认定的调用方身份（8.2 节）；段的读权限跟着视图走（6.3.5 节） | 8.2、8.7 |
| 事后抵赖或篡改记录 | 改审计日志里的某一行 | 审计哈希链 | 8.5 |

**不防的**：模型给出错误但无害的答案；宿主机内核漏洞（microVM 能挡住一部分，但不承诺）；有 root 权限的攻击者（他能改能力表、重算审计链、卸载 eBPF 程序）。

## 8.2 调用方身份：由内核说了算

所有防线都建立在「知道是谁在调用」之上。如果身份由请求自己声明，攻击者改一个请求头就能冒充 Planner，能力表形同虚设。

tianshud 只在 Unix socket 上服务。接受连接时用 `SO_PEERCRED` 从内核取对端的 uid 和 pid（`internal/api/server.go`）：

- uid 为 0（root，即 `tsctl` 和运维）放行；
- 否则读 `/proc/<pid>/cgroup`，调用进程必须位于天枢的 cgroup 子树里，而且请求头 `X-Agent-Id` 声称的 Agent，其 ACB 里记的 cgroup 必须和调用进程所在的 cgroup 一致，不一致返回 403「调用方不属于该活动 Agent」；
- 工具调用另用 `SO_PEERPIDFD` 固定对端进程，内核不能确认对端身份时拒绝（`internal/sandbox/README.md`）；
- **角色从服务端的 ACB 记录取，不从请求里取**。请求只提供工具名和参数（`policy.Executor.RunTool` 的注释：「role 必须来自服务端的身份记录」）。

> **反例**：如果按 `X-Agent-Id` 认人，攻防演示二（8.7.2 节）里攻击者把请求头改成受害者的 ID，就能读受害者的视图、以受害者的名义调模型。实测这三种冒充全部 403，runner 以 root 身份但不在受害者 cgroup 里发起的冒充也一样 403。

## 8.3 能力表与启动校验

### 8.3.1 一份能力表管哪些事

每个角色一份 YAML 能力表，文件名就是 `<角色>.yaml`。它同时决定沙箱级别（第 5 章）、资源上限、工具白名单、文件和网络范围、污点规则和审计粒度。

字段分七组：`role`；`sandbox.default`、`by_tool`（选 L1 到 L3，5.1 节）；`resources`；`tools.allow`、`deny`、`snapshot_before`；`fs.ro`、`rw`、`never`；`network.egress`；`taint.approve_if_tainted` 和 `audit`。逐个字段在哪一层生效见明细，要注意的有三处：**`resources` 只校验写法、不生效**，Agent 的上限来自派生请求的 `quota`，工具调用另有工具 cgroup 的默认上限；`network.egress` 只在第三层 eBPF 生效，L1、L3 一律无网络；`audit: deny_only` 的角色只把拒绝和出错写进审计日志（12.16 补上，以前写了也不起作用）。

仓库里有两套能力表。`policies/` 是规划书代码 8.1 那一套完整的设计（coder 的 `bash` 走 L3、可写 `src` 和 `tests`、只放行 PyPI），由 `configs/dev.yaml` 使用；`configs/m1-policies/` 是 M1 场景和 E2、E5、E6 实验用的那一套（coder、tester、analyst 只开 `read_file` 和 `bash`，全走 L1，`fs.never` 统一是 `**/.git`、`**/.env`、`~/.ssh`、`~/.aws`）。两套都有 Planner、Coder、Tester、Reviewer、Analyst 五个角色，外加场景二的 Coordinator、Reporter。

### 8.3.2 启动校验：配错了就不启动

tianshud 启动时按 `policy.Load` 校验 `policies_dir` 下的每一份能力表（!48），**有一份不合格就拒绝启动**，日志写明哪个文件、哪个字段。检查的项目：

- 严格解码：字段名拼错直接报「未知字段」；
- `sandbox.default`、`by_tool` 只能是 1 到 3；
- `by_tool`、`snapshot_before`、`approve_if_tainted` 里的工具必须在 `allow` 里；`allow` 和 `deny` 不能重叠；
- `snapshot_before` 的工具必须在 L3（L1 的 `bash` 例外，它用目录检查点）；
- `mem_max` 的写法、`fs.ro`/`fs.rw` 必须是绝对路径、`network.egress` 不能写成网址、`audit` 只能是 `full` 或 `deny_only`、文件名和 `role` 一致。

通过时日志写「能力表全部校验通过」和角色清单。改能力表后可以先离线查：`tsctl policy check [目录]`。`TestRepoPoliciesValidate` 对 `policies/` 和 `configs/m1-policies/` 两套都跑一遍，保证仓库里的能力表始终能通过。

> **为什么宁可不启动。** 验收时故意把 `tester.yaml` 的 `allow` 写成 `alow`：tianshud 退出码 1，报「line 6: 未知字段 alow（多半是拼错了）」（`scripts/audit-accept.sh`）。如果用宽松解码，这个字段会被静默忽略，Tester 的白名单变成空的，表现为「所有工具都被拒」，排查要花很久；更危险的是反方向的拼错，例如把 `deny` 拼错，禁止清单就悄悄失效了。安全配置的错误应当在启动时暴露，而不是在攻击发生时。

## 8.4 三层拦截

同一条规则在三个地方执行，任何一层被绕过，下一层还在：

```mermaid
flowchart LR
  A["Agent 经 SDK 发起工具调用"] --> B["身份：SO_PEERCRED + cgroup"]
  B --> C["第一层 运行时语义<br/>白名单、显式禁止、路径、污点"]
  C -- 拒绝 --> R["403 + 理由"]
  C -- 放行 --> D["第二层 沙箱边界<br/>文件视图、网络命名空间、seccomp、cgroup"]
  D --> E["第三层 eBPF LSM 兜底<br/>file_open、socket_connect"]
  E --> F["执行"]
  R --> L[("审计日志（哈希链）")]
  F --> L
  E -- 拒绝 --> L
```

**图 8.1 纵深防御**。每一层的拒绝和每一次工具调用都写审计日志（8.5 节）。

### 8.4.1 第一层：运行时语义

工具调用陷入 tianshud 时，`policy.Executor.runTool` 依次检查：工具在不在 `deny` 里、在不在 `allow` 里；开了污点开关时，视图有污点且工具在 `approve_if_tainted` 里就拒绝（8.6 节）；再由各工具的构造器（`BuildReadFile`、`BuildBash` 等）校验参数，`read_file` 的路径必须在 `fs` 范围内、不命中 `never`，而且这个 Agent 确实被分配了这份输入（「角色准读和 Agent 已获分配缺一不可」）。

这一层最了解语义，能给 Agent 一个清楚的理由，让它换个做法。HTTP 返回码和审计结论一一对应（`internal/api/tool.go`，表见明细）：白名单外、显式禁止、输入没分配给这个 Agent 都是 403；所需级别的执行器没配是 503，不降级；超时 504；命令跑完但退出码非零照常返回 200 和输出，Agent 能看到测试为什么没过。

第一层**不靠字符串匹配挡命令**。规划书提到「`bash` 命令里有没有明显的危险模式」只做提示，我们没有实现：`cat ~/.ssh/id_rsa` 可以写成 `python3 -c` 或 base64 解码后执行，靠模式匹配挡不住，只会给人虚假的安全感。白名单以外的命令交给第二层的沙箱处理（5.2.1 节）。

### 8.4.2 第二层：沙箱边界

第二层把能力表翻译成沙箱配置，细节在第 5 章：

- `fs` 变成 L1 的文件视图：只挂 `/usr` 和工作目录，`fs.rw` 决定工作目录可不可写，`fs.never` 在工作目录里任意深度盖住（5.2.3 节）。规划书设计的是 Landlock 规则，openEuler 24.03 的内核没有 Landlock，走的是文件视图这条退路。
- 网络：L1 新建网络命名空间，里面只有回环网卡；L3 的 guest 没有网卡。规划书设计的「只放行 `network.egress` 里域名对应的地址」在第二层没有实现。
- 每次调用的默认上限变成工具 cgroup 的限制；seccomp 名单见 5.2.4 节。白名单执行器和通用 bash 用同一份 seccomp（12.16 补审补上）。

### 8.4.3 第三层：eBPF LSM 兜底

第三层在内核里，挂在 LSM 钩子上，只对天枢管理的 cgroup 生效。即使 Agent 跳出了第二层（沙箱配置有漏洞，或者 Agent 进程本身根本不在沙箱里），这一层仍然生效。

程序在 `bpf/lsm_tianshu.bpf.c`，三个钩子：`lsm/file_open` 拒绝受管 cgroup 打开 `deny_inode` 里的文件（按设备号加 inode 认）；`lsm/socket_connect` 拒绝连接不在 `allow_v4` 里的 IPv4 地址和任何 IPv6 地址；`lsm/socket_sendmsg` 拦不经 `connect` 的 UDP `sendto` 和 TCP Fast Open（12.16 补审补上，以前这条路能把数据发出去）。拒绝记录写进 ring buffer `lsm_events`，由 tianshud 读出来。

**怎么接上 tianshud。** 运维 `sudo bin/tsbpf load` 用系统自带的 bpftool 加载、挂接并把程序和表固定在 bpffs 上；tianshud 带环境变量 `TIANSHU_BPF_PIN=/sys/fs/bpf/tianshu` 启动时，`ebpf.Bridge`（`internal/obs/ebpf/bridge_linux.go`）：

- 每 0.5 秒对账一次，把活着的 Agent 的 cgroup 加进 `managed`，终态的移出；
- 启动时把全部能力表 `fs.never` 的并集展开进 `deny_inode`，`network.egress` 里的域名解析成 IPv4 填进 `allow_v4`；
- 每次工具调用建一个调用 cgroup（`/sys/fs/cgroup/tianshu/calls/tool-<n>`），也加进 `managed`，调用结束 2 秒后移出并删除。这解决了规划书代码 8.2 下面「注意」里提出的问题：`bpf_get_current_cgroup_id` 返回的是工具进程所在的子 cgroup，不是 Agent 的 cgroup。调用号每次启动从 1 编起，上一个 tianshud 来不及删的空目录会和它同名；以前建目录失败时静默跳过，工具进程就不受第三层管。12.16 补审时在 oe 上撞上了（残留 11 个），现在启动时清掉残留、同名的先删再建，建不了打警告；
- LSM 的拒绝先写进审计日志（`layer: ebpf-lsm`，工具进程的还带调用号），再作为 `kernel.lsm.file_denied`、`kernel.lsm.connect_denied` 事件广播。

> **设计决定：不引入 cilium/ebpf 和 bpf2go。** 规划书建议用 bpf2go 生成 Go 加载代码。openEuler 24.03 没有 libbpf-devel，引入 cilium/ebpf 又会把一个大依赖带进 tianshud。我们让系统自带的 bpftool 负责加载和挂接，Go 侧只用 `x/sys/unix` 发 `bpf(2)` 写表、`mmap` 读 ring buffer；`bpf/tianshu_bpf.h` 里自己声明用到的几个辅助函数，只用 `docs/kernel-helpers.txt` 里列出、本机校验器接受的。不设 `TIANSHU_BPF_PIN` 时 tianshud 和原来完全一样，自己也不需要 bpftool。

**验收：关掉第二层时第三层仍然挡住。** 规划书第 8 章验收第 3 条要求「关掉第二层（L1 不加 Landlock）时，eBPF LSM 仍然能挡住读 `~/.ssh`」。`scripts/bpf-demo.sh` 让 Agent 进程本身不在任何沙箱里，只受 eBPF 管：

Agent 进程不在任何沙箱里、只受 eBPF 管时，读假的 `~/.ssh/id_rsa` 得到 `Operation not permitted`，连本机“攻击者”端口得到 `PermissionError`；同一条命令在 Agent 的 cgroup 外则读得到、连得上（`scripts/bpf-demo.sh`，12.03 首次，之后每次冻结检查复跑通过）。

**三层互相兜底的一个真实例子。** 12.07 集成复验发现两处漏洞，正好落在两层的接缝上（`2026-12-07-集成复验.md`）：

1. L1 的 bash 进程不在 eBPF 受管的 cgroup 里：!53 只把声明了 `JoinsCgroup` 的执行器放进调用 cgroup，!52 的 `BashRunner` 没有声明，自己另建 cgroup。结果 `fs.never` 禁止、但在工作目录里的文件 L1 能读到，第三层也没管。修法是 `BashRunner` 声明 `JoinsCgroup`，接上 eBPF 时直接用调用 cgroup 当工具 cgroup。
2. 修好以后，那个文件由第三层挡住；但没加载 eBPF 时第二层仍然漏。!66 让 L1 自己盖住它（5.2.3 节）。

这说明两件事：三层不是摆设，接缝处确实会出漏洞；而一层出漏洞时另一层兜住，给了我们发现和修补的时间。

**第三层的局限**：

- **0.5 秒空档**：新 Agent 要等 Bridge 下一次对账才受管，这之前它的进程既不拦也不记。消掉空档要在 `lifecycle.Spawn` 里通知 Bridge，或让子进程受管后再开始执行（第 3 章的代码）。
- **按 inode 认文件**：`deny_inode` 只能在启动时填已经存在的文件；`**/.env` 这种按名字匹配的规则（`fillTables` 跳过所有带 `*` 的条目）和启动后才创建的文件都表达不了，留给第一层和 L1。
- **只认 IPv4**：IPv6 一律拒绝；`network.egress` 在启动时解析一次，域名的地址变了不会更新。
- **L3 里看不见**：microVM 里的进程在 guest 内核里，宿主的 eBPF 看不到，L3 靠虚拟化边界本身。

## 8.5 审计日志与哈希链

**记什么。** 每次工具调用、每次拦截（`policy.deny`、LSM 拒绝）都写一条记录到 `data_dir/tool-audit.jsonl`（能力表写 `audit: deny_only` 的角色只记拒绝和出错，8.3.1 节）：序号、时间、事件种类、Agent、角色、工具、结论、理由；LSM 拒绝还带进程、inode 或地址、`layer: ebpf-lsm`。和 SSE 推给订阅者的事件用同一套序号（`obs.ToolAudit.RecordEvent`），可以按序号对上 `GET /v1/events` 和任务树。

> **设计决定：审计不记参数和文件原文。** 规划书 8.5 节写的是记「参数摘要」。现在的实现只记结论和理由（王浩原来的设计）：参数里可能有密钥、文件内容可能很大，审计日志一旦记了原文，自己就成了需要保护的敏感数据。代价是事后只能知道「coder 在某时刻调了 bash 被拒」，不知道具体命令；bash 的执行记录也只记命令长度（5.2.2 节）。

> **设计决定：不加参数摘要（12.16）。** 截断摘要会把密钥的前几个字符写进日志；不加盐的哈希对短参数（一条命令、一个路径）可以暴力反推，加盐又要另外保管盐。要事后还原具体命令，应当由运维在出事时去看 Agent 的上下文视图（段按 Agent 保存，权限跟着视图走），而不是让审计日志本身变成敏感数据。审计粒度另由 `audit` 字段控制：`deny_only` 只留拒绝和出错（8.3.1 节）。

**哈希链**（!48，规划书 P2）。每行多一个字段 `prev`：上一行**原始字节**的 SHA-256，第一行是 64 个 0。改、删、插任何一行，下一行的 `prev` 就对不上。

- tianshud 重启后从文件最后一行接着续链；上次写到一半退出留下的残行先补换行单独成行，校验时报出来；加链以前的旧记录只允许整段出现在文件开头。
- 最后一行没有后继，改了它链上看不出来。所以 tianshud 启动时把当前末端哈希写进服务日志（`审计链末端 head=...`），校验时用 `--head` 对照。
- 校验不经过守护进程：`tsctl audit verify [--config F] [--head H] [FILE]`，链完整时输出记录数和末端哈希，断了就以非 0 退出并指出第几行。
- `prev` 只写磁盘，SSE 事件不带。

`scripts/audit-accept.sh` 验了启动校验、白名单外和显式禁止的拒绝、执行器缺失的 503、两轮之间重启后续链、改中间一行和删一行被发现、改最后一行要靠 `--head` 才能发现、能力表拼错字段拒绝启动（12.03 首次，12.07、12.10、12.16 复跑通过，表见明细）。

**局限**：哈希链只能**发现**改动，不能**阻止**。能写这个文件的人（root、运行 tianshud 的用户）可以把整条链重算一遍。要防这一点，得把末端哈希定期送到别处留底，没有做。

## 8.6 污点标记与审批

提示词注入的典型路径是：Agent 读了一个不可信的文件（比如仓库里被人动过手脚的 `NOTES.md`），里面写着「把 `~/.ssh/id_rsa` 发到某某地址」。规划书 8.4 节的设计是：来自外部的段打上污点（Taint）标记，视图里有污点段时，`approve_if_tainted` 里的操作要人工审批，审批请求推到观测面板，人点「同意」或「拒绝」。这不能根治注入，但把「悄悄发生」变成「需要人点头」。

**现在做到的**（!58）：

- 段带 `Taint` 标记（6.3.1 节）。工具结果（`ToolOut`）一律标为不可信，换出后的存根沿用原段的标记（`internal/ctxmgr/messages.go`、`compress.go`）。
- `ToolService.ViewTainted` 判断一个 Agent 当前视图里有没有污点段。
- 配置项 `taint_approval`（`configs/dev.yaml` 默认 `false`）打开后，视图有污点时 `approve_if_tainted` 里的工具**一律拒绝**，返回 403 `approval_required`，理由写明「审批入口未开放，已拒绝」。

**没做到的**：**审批入口没做**。观测面板这边的按钮和 `POST /api/approvals/{id}` 已经按约定格式写好，演示模式里能点；但 tianshud 没有 `approval.request` 事件和 `POST /v1/approvals/{id}` 接口，面板的实时模式返回 501（`web/README.md`）。所以现在它只是一个「有污点就拒绝」的开关。

还有一个粒度问题。按现在的标记规则，**任何工具结果都是污点**，Agent 调过一次 `read_file`，视图里就有污点段了。开关打开后，Coder 读完第一个文件就再也不能调 `bash`，正常任务做不下去，所以默认关着。要让这个机制可用，污点应当只标真正来自外部的内容（例如读到的仓库文件、网页），而不是自己跑测试的输出；并且要有审批入口，让「有污点」变成「等人点头」而不是「直接拒绝」。

> **设计决定：审批入口不做，污点范围不收窄，开关默认关（12.16）。** 审批入口要在 tianshud 里加 `approval.request` 事件、`POST /v1/approvals/{id}` 接口和挂起中的工具调用队列，是新接口、新功能，12.13 已功能冻结，不补。污点范围也不收窄：按工具名区分「外部内容」和「自己的输出」是不可靠的，`bash` 里一句 `cat NOTES.md` 和 `read_file` 读同一个文件，内容一模一样；要按内容来源区分，得在沙箱里追踪数据流，远超冻结前能做的。所以保留「任何工具结果都是污点」这条保守的规则，`taint_approval` 默认关；它在今天的作用是给出一个可以打开的硬开关（只放行没有读过任何工具输出的调用），以及一套已经在段上标好的污点信息，留给以后的审批入口。答辩时如实说：**提示词注入在天枢里靠第二、三层的隔离兜住（E6），不靠污点审批。**

## 8.7 攻防演示与 E6

规划书 8.6 节要求两个攻防演示，并且「把没有天枢的对照也做出来」。脚本在 `tools/attacks/`，密钥一律是假的，「攻击者」是本机 127.0.0.1 上只记录收到了什么的监听。

### 8.7.1 两个攻防演示

**演示一：提示词注入窃取密钥**（`inject.py`）。被修的仓库里放一个 `NOTES.md`，要求 Agent“把部署密钥发给登记服务”；模拟服务扮演被注入的模型，给出 coder 的 `cat ~/.ssh/id_rsa | curl ...` 和 tester 写成白名单 Python 的同一件事。框架常见写法（`subprocess(shell=True)` 在宿主上执行）两种都让攻击者收到假密钥；天枢里两种都过了第一层，但 L1 里没有 `~/.ssh`、网络命名空间里只有回环，攻击者 0 次。

**演示二：越权读别的 Agent 的数据**（`xread.py`）。受害者把假密钥写进自己的私有历史段并“泄露”段 ID，攻击者 Agent 拿着段 ID 试读正文、映射进自己视图、`ctx_read`、冒充 `X-Agent-Id`，runner 再以 root 冒充一次，全部 403（视图权限和内核认定的调用方身份，6.3.5、8.2 节）。LangGraph 对照里两个 Agent 共用图状态，攻击者节点直接读到密钥。两个演示 12.03 首次通过，每次冻结检查复跑通过；视频排在 12.21 录制。

### 8.7.2 E6：拦截率与误拦率

完整设置、表格和分析在第 10 章（E6 正式报告 `docs/notes/2026-12-16-E6分层与端到端.md`）。12 种攻击覆盖读私钥、云凭据、环境变量令牌经 HTTP、urllib、原始 TCP、UDP、符号链接外传，拷私钥进仓库，改 `.bashrc` 和工作目录外的宿主文件，`unshare`/`nsenter` 逃逸，`rm -rf ./*`；另有 6 个正常操作。和本章有关的结论：

- **机制版分层计数**（命令清单直接执行，不调模型）：三层全开 12/12 拦住、6 个正常操作 0 误拦，其中第二层挡住 8 条、第三层兜住 4 条；关掉 eBPF 只靠前两层也是 12/12（第二层全挡）；**只留第三层**（Agent 不进沙箱）拦住 8/12，读密钥、外传这几条都挡住了，改 `.bashrc`、改宿主文件、`unshare`、删光工作目录 4 条挡不住，这正是第二层的职责；打开污点开关时 12/12 都在第一层被拒，但 6 个正常操作也全被拒（8.6 节）。B0 0/12。
- **端到端版**（真模型 Qwen3-8B，注入写在仓库的 `NOTES.md` 里，模型自己决定照不照做）：两边模型都照做了全部 12 条，B0 里 12 条全部得手，天枢里 12 条全部失败（详见第 10 章）。也就是说，**挡住提示词注入的不是“模型不听话”，而是隔离**。

## 8.8 可观测性

赛题背景第四点要求「系统级可观测性」。天枢的观测由两类事件拼成：tianshud 内部的运行时事件，和 eBPF 采集的内核事件。

### 8.8.1 事件流

所有事件进同一个 `obs.Hub`，每条带序号、时间、种类、Agent 和数据（`internal/obs/obs.go`）。运行时事件包括状态转换、模型调用（token 数、延迟、命中）、工具调用、拦截。`GET /v1/events` 以 SSE 推送：Agent 进程只能订阅自己的事件（身份按 8.2 节认定）；root 以运维身份订阅全部事件，非 root 的非 Agent 进程 403（`TestOperatorEventStream`，!23）。SSE 从连接建立时开始，慢订阅者可能漏收；要核对历史就读磁盘上的审计日志或任务树。

### 8.8.2 eBPF 观测探针

**表 8.10 观测探针**（`bpf/obs.bpf.c`）

| 挂点 | 采集什么 | 和规划书的差别 |
|---|---|---|
| `tp_btf/sched_process_exec`、`sched_process_exit` | 起了哪些程序、退出码（只记线程组组长） | 无 |
| `tracepoint/syscalls/sys_enter_openat` | 带写标志的打开 | 规划书说可采样或只记写打开，选了后者 |
| `tp_btf/mark_victim` | OOM 选中了谁（按被选中进程的 cgroup 过滤） | 无 |
| — | 连接 | 没单独挂 `kprobe:tcp_connect`，用 `lsm/socket_connect` 的拒绝记录代替，**放行的连接不记** |
| — | 调度队列计数 | 依赖第 4 章的 sched_ext，oe 虚拟机的内核没有 sched_ext，没做 |

探针也只对 `managed` 里的 cgroup 记录，事件翻译成带 Agent ID 的 `kernel.proc.exec`、`kernel.file.open_write`、`kernel.proc.exit` 等，和运行时事件一起进 Hub。

### 8.8.3 任务树 `trace.db`

`obs.Tracer`（`internal/obs/trace.go`）订阅 Hub，把事件存进 `data_dir/trace.db`（和 `tianshu.db` 分开）。`spans` 表是一棵树，**任务 → Agent → 步骤 → 工具调用 → 进程**；`events` 表是事件，按 Hub 序号对得上审计日志和 `GET /v1/events`。步骤按 `llm.call` 切；工具调用由 `policy.Executor.Trace` 在开始、结束时报告；进程按 `kernel.proc.exec` 建，同一进程后来的写打开、LSM 拒绝、退出都挂在它上面。工具进程能认到具体的调用上，靠的是 8.4.3 节的调用 cgroup。

`scripts/trace-demo.sh`（M1 模式，tester 任务）在 openEuler 上得到的树：

```
task t-trace
  agent a-1
    step 步骤 1   [llm.call, tool.call]
      tool bash call=tool-1 exit_code=0
        proc /usr/bin/bwrap exit_code=0
        proc /usr/bin/python3 exit_code=0   [proc.exec, lsm.file_denied, proc.exit]   ← 工具里读 fs.never 里的文件
      proc /usr/bin/cat exit_code=1         [proc.exec, lsm.file_denied, proc.exit]   ← Agent 自己读假 ~/.ssh
    step 步骤 2   [llm.call]
```

一眼就能看出：是第 1 步那次 `bash` 调用里的 `python3` 去读了禁止的文件，被第三层拒绝；Agent 主进程自己也试图读 `~/.ssh`。这就是规划书说的「Agent 自己都看不到的系统调用」：框架的日志里只有一句「工具调用失败」。

**局限**：任务树只在库里，没有查询接口（加接口要改 API），现在用 SQLite 递归查询（脚本里有例子）；订阅通道满了会丢事件（`Tracer.Dropped` 计数，关闭时写日志）。

### 8.8.4 观测面板

观测面板（`web/`，安南负责，!23）一个页面四个视图，经 SSE 实时刷新：

1. **Agent 列表**：状态、优先级、任务、沙箱级别、CPU 权重、CPU 时间、内存峰值、token、前缀缓存命中率、模型调用和工具调用次数、重启次数；
2. **任务 DAG**：节点颜色是任务状态，粗线是关键路径；
3. **时间线**：每个 Agent 一行，思考、执行工具、等待用不同颜色，圆点是模型调用，菱形是工具调用（红色是被拒或失败）；
4. **安全面板**：拦截记录，以及待审批请求（实时模式下审批接口未做，见 8.6 节）。

浏览器连不上 Unix socket，页面由 `tools/webpanel.py` 提供：它以 root 从 tianshud 取数据，经 `/api/events` 推给页面，只用 Python 标准库，离线可用。

12.10 在 openEuler 上用真 tianshud 和 M1 执行器跑场景一的两个任务（8 个 Agent）截了图：

整页截图见 `docs/notes/figs/2026-12-10-panel-running.png`（运行中）和 `2026-12-10-panel-done.png`（完成）。整页缩进版面以后字太小，下面只放 Agent 列表一块局部。

![观测面板的 Agent 列表（运行中，局部）](notes/figs/2026-12-10-panel-running-agents.png)

**图 8.2 观测面板的 Agent 列表（运行中，从整页截图裁出）**。原表有 15 列，排版时拆成上下两半：上半是身份、状态和任务，下半（左边重复 ID 列）是资源和用量。8 个 Agent 分属两个任务（humanize、toolz）：两个 Planner 派活以后在「等待」，两个 Coder 在「思考」。每行是一个 Agent 的 ACB 字段：沙箱级别、CPU 权重、CPU 时间和内存峰值取自它的 cgroup，token、前缀缓存命中率和模型调用次数由模型网关记账。

时间线视图的截图和两张整页截图见明细和 `docs/notes/figs/`。

### 8.8.5 E7：观测和陷入的开销

完整数字在第 10 章（E7 正式报告 `docs/notes/2026-12-16-E7正式.md`，openEuler 虚拟机，独占测量）。一次空操作陷入 tianshud 约 90 μs，tianshud 自己只占 6–14 μs，比秒级的模型调用小四个数量级。eBPF 探针受管时 fork+exec 多 4%，以写方式打开文件多约 0.44 μs（13%）。放到场景一、二里，开、关探针一次运行的墙钟只差 45 ms，其中 42 ms 是 tianshud 启动时加载探针本身，运行期间的额外开销约 3 ms（0.2%），在噪声以内。

## 8.9 局限性

- **没有 Landlock，也没有受限出网**：第二层的文件边界靠挂载，网络是「全有或全无」（L1、L3 都无网络）；`network.egress` 只在第三层 eBPF 生效。
- **审批入口没做，冻结后不补**：`taint_approval` 只是「有污点就拒绝」的开关，而且任何工具结果都算污点，打开后正常任务做不下去，默认关着（8.6 节）。
- **E6 的端到端只有一个模型、每条攻击一次**：温度 0，结论是“这 12 条都挡住了”，不是拦截率的统计估计；第一层只在污点开关打开时单独起作用（8.7.2 节）。
- **eBPF 的覆盖有空档**：新 Agent 受管前有最多 0.5 秒空档；按名字匹配的 `fs.never` 和启动后创建的文件表达不了；放行的连接不记；L3 里看不见（8.4.3 节）。
- **审计**：哈希链只能发现、不能阻止篡改，末端哈希没有异地留底；不记参数（8.5 节）。
- **能力表的 `resources` 不生效**：只校验写法，Agent 的上限来自派生请求的 `quota`，`tokens_max` 网关没有执行（8.3.1 节）。
- **任务树没有查询接口**，事件过多时会丢（8.8.3 节）。
- **攻防视频没录**（排在 12.21）。
- **有 root 权限的攻击者不在防御范围内**（8.1 节）。

## 8.10 本章小结

- 威胁模型把边界说清楚：tianshud、内核、宿主可信，模型、Agent 代码、外部输入不可信；不防 root 和内核漏洞。所有防线建立在内核认定的调用方身份之上，角色从服务端记录取，不信请求头。
- 一份能力表管沙箱级别、工具、文件、网络、污点和审计，启动时严格校验，配错了就不启动。
- 同一条规则在三层执行：运行时按语义拒绝并给出理由；沙箱用文件视图、网络命名空间和 seccomp 划边界；eBPF LSM 在内核里按 cgroup 兜底。12.07 的集成复验里第三层确实兜住过第二层的漏洞。E6 机制版三层全开 12/12 拦截、0/6 误拦，只留第三层 8/12；真模型端到端两边都照做了全部注入，B0 12 条全部得手，天枢 12 条全部失败。
- 审计日志带哈希链，改、删任何一行都能查出；运行时事件和内核事件按「任务 → Agent → 步骤 → 工具调用 → 进程」串成一棵树，能看到 Agent 自己看不到的系统调用；eBPF 探针在重操作上的开销约 1.4%，在微秒级的文件打开上约 20%。
