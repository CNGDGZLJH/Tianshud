# 决策记录

重要的技术决定记在这里：日期、决定、理由、谁定的。改决定时不删旧条目，加一条新的。

## 2026-11-18 仓库与工程基建（安南）

- **托管**：官方分配的 eduxiji GitLab 项目，不另开 GitHub/Gitee。项目可见性暂时保持现状；规划书 PDF 不进仓库（写在 `.gitignore`）。
- **许可证**：木兰宽松许可证第 2 版（MulanPSL-2.0），和“基于国产开源操作系统”的定位一致。
- **Go 模块名**：`tianshu`；`go.mod` 写 `go 1.22`（规划书定的最低版本），开发机可以用更新的 Go。
- **依赖**：Go 只用 `gopkg.in/yaml.v3`；Python SDK 只用标准库；开发依赖锁版本，见 `requirements-dev.txt`。
- **socket 路径**：`/run/tianshu/tianshud.sock`（2.5 节），开发配置也用它；`make run` 在目录不可写时用 sudo 建一次。环境变量 `TIANSHU_SOCK` 优先。
- **分支缩写**：安南 `an/`、刘金河 `ljh/`、王浩 `wh/`。
- **CI**：项目没有可用的 Runner，先用本地 `pre-push` 钩子跑 `make check`；`.gitlab-ci.yml` 已写好，注册 Runner 后启用。
- **以规划书为准**：骨架里的类型、字段名、接口、路径一律照规划书原文；规划书没有写到的地方（例如各包的接口方法）才由负责人补充。

## 2026-11-18 骨架对齐规划书（安南）

队友检查时发现骨架和规划书有不一致的地方，统一改回规划书的写法：

- `sched.Resources` 应为 4.5 节的五维向量 $(d_{mem}, d_{cpu}, d_{llm}, d_{kv}, d_{vm})$，骨架误写成三维；由刘金河的 `ljh/sched`（MR !5）改正。
- `ctxmgr` 的 `Kind`、`Segment`、`View`、`Message` 改回代码 6.1 原样（去掉骨架自加的 `Role` 类型，正文字段用 `Blob`）。
- 去掉骨架自加的 `GET /v1/health`（表 2.1 没有），`tsctl` 只保留规划书提到的子命令。
- 开发配置的 socket 改回 `/run/tianshu/tianshud.sock`（2.4 节验收标准用的路径）。
- Python SDK 的接口改成代码 3.2 原样（`task()`、`context()`、`llm(ctx, tools=...)`、`reply.tool_call`、`ctx.append_tool_result`、`exit()`、`spawn(role, inherit_ctx, deps)`）。
- 模拟服务的剧本目录改回 `tools/scripts/`（代码 2.2 的用法）。

规划书里有两处要等接口冻结时一起定：SDK 的 `exit()` 在表 2.1 里没有对应接口；代码 6.1 的注释说 `System` 段包括角色说明，6.4 节又说角色说明要拆到共享段之后。

## 2026-11-18 和陈鹏飞老师确认的事项（安南）

规划书前言“需要和陈鹏飞老师确认的事”的结论：

1. DeepSeek 报告：不用管“老师说的是哪一篇”。第 6 章照现在的写法，V3.2、V4、V4.1-Flash 三篇都参考。
2. 白板上的“多机：substrate”：我们的理解是对的，指 Google 开源的 Agent Substrate。天枢只做单机，把它作为多机方向的对照和“未来工作”。
3. 初赛不需要现场演示。演示视频仍按第 11 章准备，作为答辩材料。

## 2026-11-29 模型网关与模型调用接口（安南）

规划书 4.6 节、第 4 章第 5 步没写到、由我定的地方（分支 `an/gateway`）：

- **令牌桶**：容量等于 `tokens_per_min`，按每秒 `tokens_per_min/60` 匀速补充，启动时是满的。排队时按预估 token 数预扣（prompt 按 `ctxmgr.EstimateTokens` 同样的规则估计，加上 `max_tokens`），回复到了再按 `usage` 的实际输入加输出补扣或退回，所以桶可以暂时为负。一个请求比整个桶还大时，等桶满就放行，不会永远等下去。`max_inflight`、`tokens_per_min` 为 0 表示不限。
- **优先级出队**：同一后端的队列按 `ACB.Priority` 从高到低，同优先级先来先发；严格按队头放行，队头放不下（并发满了或令牌不够）后面的也不插队，免得关键路径上的大请求被低优先级的小请求饿死。
- **全局 token 上限** `max_tokens`：计入上限的是全部后端累计的输入加输出 token；已用量达到上限后新请求一律拒绝，接口返回 429。排队期间用完上限的，放行时再查一次。后端出错的调用不记用量。
- **记账**：`prompt_cache_hit_tokens`（DeepSeek、模拟服务）记为缓存命中；vLLM 用 OpenAI 格式的 `prompt_tokens_details.cached_tokens`，也认。每次成功调用累加到 `ACB.Usage` 的 `prompt_tokens`、`cached_tokens`、`output_tokens`、`llm_calls`。
- **密钥缺失**：`api_key_env` 指的环境变量没设时，该后端照样建好，调用时返回“缺哪个环境变量”的错误，不影响 tianshud 启动。
- **工具调用的回复格式**：后端都按纯文本回复。整个回复（可以包在 ```` ```json ```` 代码块里）是一个带非空字符串字段 `"tool"` 的 JSON 对象时，视为工具调用 `{"tool": 名字, "args": {参数}}`，其余都是正文。请求里带了 `tools` 时，网关在 messages 最后附一条系统消息说明可用工具和这个格式；放在最后是为了不打断各 Agent 共享的前缀（6.4 节）。后端返回标准 OpenAI 的 `message.tool_calls` 时（3090 上的 vLLM 0.8.5 开了 hermes 工具调用解析，模型名 `qwen3-8b`；DeepSeek 也是）优先用它，只有没有时才按文本约定解析；所以请求里同时按 OpenAI 格式声明 `tools`，参数先声明成任意对象（能力表里还没有参数的 JSON Schema），合法性由工具调用接口检查。原生工具调用没有正文，存进视图时按文本约定写成 `{"tool", "args"}`；视图里 `role=tool` 的工具结果段没有 `tool_call_id`，发给后端时改成用户消息（前面加“工具结果：”）。
- **视图怎么变**：模型的回复存成 `History` 段追加进调用者的视图（代码 3.2 里 Agent 只追加工具结果，回复由 tianshud 记）。请求体可以带 `messages`，先作为 `History` 段追加进视图再拼 prompt。`ctxmgr` 现在用内存记每个 Agent 的当前视图（`ViewOf`、`AppendTo`），持久化按 6.9 节第 2 步做。
- **状态**：Agent 发模型调用时，不在 THINKING 的先经 `lifecycle.Transit` 转到 THINKING（READY→THINKING、ACTING→THINKING），回复后保持 THINKING，接下来由工具调用或退出改变状态。
- **上下文接口的最小实现**：SDK 的 `ctx.append` 要用 `POST /v1/ctx/segments` 和 `POST /v1/agents/{id}/ctx`，M1 离不开，所以一起接上（只放内存）。新建段的请求体 `{"role", "content", "kind"}`，`kind` 取 `system`、`shared`、`task`、`history`、`tool`、`summary`，不写时 `role` 为 `system` 的算 `system`，其余算 `history`；返回 `{"id", "tokens"}`。视图操作现在只支持 `{"op": "map", "refs": [...]}`，返回 `{"version", "refs"}`，`unmap`、`compress` 返回 501。`GET /v1/ctx/segments/{id}` 只能读自己视图里有的段，否则 403（6.7 节）。三个接口都只能由 Agent 自己调用。
- **`TIANSHU_AGENT_ID`**：3.4 节说 Agent 的环境变量里有自己的 ID，`lifecycle` 原来没有设置，SDK 的 `rt.self()` 会失败；`Spawn` 和 `Restart` 起进程时补上（`TIANSHU_SOCK` 从 tianshud 的环境继承）。
- **KV 准入、缓存亲和**：只留接口（`gateway.KVAdmission`、`gateway.Affinity`、`Request.Prefix`），第 3 周实现（见 2026-12-03）。

## 2026-11-29 3090 上的 vLLM（安南）

规划书 2.1、6.8 节和 6.9 节第 7 步没写到的细节：

- **端口**：3090 上的 `127.0.0.1:8000` 已被别人的服务占用，vLLM 改听 `127.0.0.1:18000`；开发机这边仍是 `127.0.0.1:8000`（`configs/dev.yaml` 不变），转发时把本机 8000 接到远端 18000。
- **按需起停**：3090 多人共用，不长期占卡。`scripts/vllm-3090.sh start` 挑空闲显存最多的卡，`--gpu-memory-utilization` 取 0.6 和“剩余显存的 85%”中较小的；用完 `stop`。
- **默认打开工具调用**（`--enable-auto-tool-choice --tool-call-parser hermes`）：SDK 的 `llm(ctx, tools=...)` 会带 `tools`，不开的话 vLLM 返回 400。
- **前缀缓存指标按块计**：0.8.5 的 `vllm:gpu_prefix_cache_hits_total` 是命中的 KV 块数（一块 16 token），和模拟服务、DeepSeek 返回的命中 token 数不是一个单位；比较时乘块大小（`bench/vllm_metrics.py` 的 `prefix_hit_tokens`）。

## 2026-11-29 场景一的四个角色和 5 个任务（安南）

规划书没有写到、这次自己定的：

- **被修的库**：humanize 4.12.3（MIT）和 toolz 1.0.0（BSD 3-Clause），纯 Python、没有依赖、导入快。快照只留包本身，去掉翻译和自带测试；`repos/` 排除在 ruff 之外，保持原样。
- **角色怎么分工、怎么通信**：Planner 由任务启动，派生另外三个；派活、交接、打回都走信箱（7.1 节表 7.1 的用法），队伍名单放黑板 `swe-team-<Planner ID>`（键里不能有 `/`，路由 `{key}` 只匹配一段）。子 Agent 收到 `kind=notify`、正文以「收工」开头的消息就退出，Planner 再 `wait` 回收。Reviewer 最多打回 3 次。
- **Agent 不知道库在哪**：工具的路径一律相对库的根目录，库的位置由 `POST /v1/tasks` 的 `workdir` 告诉 tianshud（新加字段，待三人同意），子 Agent 继承父 Agent 的。
- **模拟服务的剧本按规则选回复**：每个角色一个文件，按「【角色：…】」「【任务：…】」标记匹配，第几条回复由视图里 assistant 消息的条数决定；这要求 tianshud 把模型回复追加进 Agent 的视图。原来按全局顺序给回复的数组剧本照旧能用。
- **工具调用的回复格式**：已和模型网关（MR !15）对齐，回复是 JSON `{"tool": 名字, "args": {...}}` 时视为工具调用。
- **SDK 的通信接口**：照第 7 章的名字加在 `Agent` 上：`send`、`recv`（超时返回 `None`）、`publish`、`subscribe`、`board(key)` 的 `get`/`cas`（冲突抛 `BoardConflictError`，带当前版本）；`wait` 加 `timeout_s`。
- **run.py 的输出**：列名照 `bench/collect.py` 的 `COLUMNS`，末尾加 `task`、`n_agents` 两列（collect 会把多的列放到最后）；`cost_cny`、`p95_latency_ms` 先留空，等网关记账和事件流接上。

## 2026-12-03 上下文管理器第 1 到 4 步（安南）

规划书 6.3、6.5、6.9 节没写到、这次自己定的（分支 `an/ctxmgr`）：

- **正文和段分两层**：定义 6.1 说“段的 ID 是内容的 SHA-256”。照字面做，同一段话被 Agent A 当私有历史写入后，Agent B 再写同样的话拿到的是 A 的段（属主 A），以共享段身份写入也拿到 A 的历史段，属主和 Kind 会串（!19 审查时发现：两个 Agent 的工具输出一样时，后来的那个映射会 403）。现在**正文**按内容的 SHA-256 去重，存在 `blobs/<哈希>`；**段 ID** 是 Kind、角色、属主、Taint 和正文哈希合起来的 SHA-256。共享段（system、shared）没有属主，内容相同就是同一个段；私有段各是各的，正文仍只存一份。验收标准“五个 Agent 共用同一份仓库说明时 `blobs/` 里只有一份”不受影响。
- **存储位置**：数据目录下单独的 `ctx/`：`ctx/ctx.db`（SQLite，表 `segments`、`view_versions`）和 `ctx/blobs/`。不和 `tianshu.db` 共表，各管各的结构。
- **引用计数**：数的是当前视图里的每次出现，加上活着的存根对完整段的引用；重启时按恢复出的当前视图重新数，库里记的只作参考。旧版本视图不占引用（检查点要钉住某个版本时再加）。
- **回收**：引用计数为 0 且超过宽限期（默认 10 分钟）的段由后台每分钟回收一次；宽限期保住“刚建好、还没映射、正要随消息发出去”的段。正文没有别的段用时才删文件。Agent 退出时释放视图（`ctxmgr.Release`）还没接到生命周期上，要刘金河那边给一个退出回调。
- **视图版本**：每次修改（map、unmap、追加、派生、改预算、回滚）存一个新版本进 `view_versions`，旧版本不删；`Rollback(agent, 版本)` 把旧版本的内容作为新版本恢复。释放的视图留一个空的新版本，同名 Agent 再用时版本号接着往下编。
- **排序**：System、Shared、Task 段按段的创建先后（所有 Agent 一致，前缀才相同）；History、ToolOut、Summary 三种**合成一组**，按在视图里的先后（保持对话顺序，同一句话说两次也在各自的位置上）。原来全部按创建先后，重复的历史会被排到第一次出现的位置；代码 6.1 字面上按 Kind 分组，工具结果会被排到全部历史之后、和调用它的回复分开，摘要会排到最新的历史后面（`an/ctx-compress` 改）。
- **map 去重**：System、Shared、Task 段在视图里已经有了就不重复映射（同一份 issue 被转发几次只占一份）；历史和工具结果照样追加。
- **派生继承**：`POST /v1/agents` 带 `parent` 时默认按引用继承父视图（`inherit_ctx` 为 false 时不继承），子视图 = 父视图的引用 + 子 Agent 已经写的段。
- **消息和段互转**：`role=system` 存成没有属主的 System 段，`role=tool` 存成带 Taint 的 ToolOut 段，其余是私有 History 段（`ctxmgr.FromMessages`、`Import`）。每个角色不同的说明不要用 system 角色写，要用 shared 或 task 段（6.4 节的注意）。System、Shared 段里出现时间戳、UUID 时记一条警告日志。
- **换出**：工具结果超过 2000 token 时，完整输出另存一段，返回给 Agent 的句柄是存根：一行说明（大小、行数、完整段 ID、怎么用 `ctx_read`）加开头 5 行、末尾 15 行（pytest、编译器的汇总在最后），每行最多 200 字符。工具结果段一律带 Taint，归调用方所有。
- **ctx_read**：内置工具，不经沙箱，所有角色都能用，参数 `{"id", "start", "end"}`（行号从 1 开始，`end` 为 0 读到尾）。只能读调用方视图里的段或视图里存根换出的完整段，否则 403；一次最多约 1500 token、每行最多 1000 字符，没读完时结尾写明下次从哪行开始。读到的内容像普通工具结果一样存成段、返回句柄。`GET /v1/ctx/segments/{id}` 的读权限也按这个规则。

## 2026-12-03 压缩：算法 6.1（安南）

规划书 6.5 节、6.9 节第 5 步没写到、这次自己定的（分支 `an/ctx-compress`）：

- **什么时候压**：每次模型调用拼 prompt 之前，视图超预算就压（压到预算的 70% 以下）；Agent 也可以主动 `{"op": "compress"}`，或者 `{"op": "budget", "budget": N}` 改预算后马上压。预算默认取配置的 `context.budget`（0 不限）。一次压缩只产生一个新版本，旧版本保留，发 `ctx.compressed` 事件（`before`、`after`、`steps`、`version`）。
- **换出**：从最旧的工具结果开始换成存根（存根指向原来的段，`ctx_read` 仍能读），200 token 以下的不换（存根本身就有几十 token），最新的够了就不动。
- **丢弃**：我们没有单独的“思考段”。Qwen3 等模型的回复带 `<think>…</think>`，最后一条回复之前的回复去掉思考块，换成新的历史段（V4 的规则：工具调用链结束后丢弃思考）。
- **摘要**：取最旧的、合计覆盖一半历史 token 的历史类段（历史、工具结果、摘要），少于 2 段不摘要；用 6.9 节的提示词经模型网关请求（`max_tokens` 600），用量记进 Agent 的 ACB。摘要段 Kind 是 Summary，所有者是这个 Agent，角色 user，正文以「【之前工作的摘要】」开头，放在被替换的第一段的位置。摘要调模型期间不持锁；这期间视图变了就放弃这次摘要。摘要失败（后端出错、返回空）不中断模型调用，记一条警告，退到重置。
- **重置**：只留系统提示、共享段、任务说明、最新的摘要；最后一条历史放得下也留着（不然 Agent 刚说的那句话没了）。
- **默认只开换出和丢弃**：按 6.9 节的退路，摘要默认关，`context.compress: full` 才开。模拟服务的剧本按视图里 assistant 消息条数挑回复，摘要请求会打乱它，所以用模拟服务跑场景时别开摘要。
- **E2 消融的开关**（`configs/*.yaml` 的 `context` 一节）：`layout: naive` 按框架默认顺序拼 prompt（关掉稳定前缀）；`swap_out: false` 关掉换出；`compress: off`、`swap-drop`、`full`。

## 2026-12-03 网关的缓存亲和与 KV 准入（安南）

规划书 6.6 节、4.6 节第 3 条，第 3 周的两项 P1。书上没写细、这次自己定的：

- **前缀指纹按拼好的消息算**：取发给后端的前 3 条消息（角色加正文）的 SHA-256 前 16 位，不用视图里段 ID 的顺序。后端的前缀缓存认的是实际发出去的前缀，这样和上下文管理器怎么排序无关；稳定前缀布局下前 3 条是系统提示、共享段、任务，同一组 Agent 的指纹相同。`Request.Prefix` 只做记录。
- **出队怎么亲和**：每个后端记最近放行的 8 个指纹（vLLM 的前缀缓存按 LRU 淘汰，太久的多半已被挤掉）。和队头优先级相差小于 `affinity_window` 的请求里，先发指纹最近被服务过的；`affinity_window: 1` 表示只在同优先级里亲和，`0` 关闭（E2 消融用）。亲和挑的请求放不下（令牌桶、KV 准入）就退回队头；一个队头最多被越过 4 次，之后不再越过它。
- **实例**：配置里 `group` 相同的后端当作同一模型的几个实例，请求发到最近服务过它指纹的实例，没有就发到排队加推理最少的；现在只有一台 3090，`group` 先不配，留给 E2、E8 多实例时用。
- **KV 准入**：`kv_capacity_tokens` 配了才检查，在推理的请求预估 token 加上新请求不超过容量的 `kv_ratio`（默认 0.9）；后端空闲时一律放行，比容量还大的请求不会永远等。vLLM 的容量随 `--gpu-memory-utilization` 变，开发配置里写的是 0.6 时的 48,752。和刘金河五维资源向量里的 `kv` 维的对接（准入在调度器还是网关算）还要三人定，现在只在网关里做。
- **记录**：`llm.call` 事件多了 `prefix`（指纹）、`warm`（指纹在最近服务过的里面）、`jumped`（因亲和插队）三项；`Gateway.Stats()` 给每个后端的放行数、热的次数、插队次数，E2 的「加缓存亲和」一档用它们解释命中率的变化。
- 原来留的空接口 `gateway.Affinity` 没有调用方，删掉，换成上面的实现。

## 2026-12-03 内核路线（规划书 2.3 节）

- **比赛环境采用路线二。** 保留 openEuler 26.09 用户态，使用基于 openEuler 源码自行构建的 `6.18.48-schedx2` 内核。原发行版内核未启用 `CONFIG_SCHED_CLASS_EXT`。真机已核对 `/sys/kernel/sched_ext/state` 为 `enabled`，`/sys/kernel/sched_ext/root/ops` 为 `tianshu`，并观察到 Agent 的三种类别写入 `cg_class`。负责人为刘金河。[第 3 周验证记录](notes/2026-12-04-第3周scx.md)
- **兼容退路为路线三。** 在没有可用天枢 sched_ext 策略的机器上，配置 `enforcer: cgroup`，以 `cpu.weight` 执行类别权重，保留用户态 DAG、准入和 PSI 反馈。选择 `sched_ext` 后若启动时检测不到可用策略，守护进程回退到 cgroup 权重。实验记录实际使用的执行器，只有真实启用天枢策略的运行才纳入 E1 的 sched_ext 组。

## 2026-12-03 接口冻结基线（规划书表 2.1、代码 3.1）

- 冻结范围为表 2.1 的 HTTP 方法与路径、已发布的请求与响应约定，以及 ACB 的字段、JSON 名称和既有语义。基线见 [路由声明](../internal/api/types.go)、[接口说明](api.md) 和 [ACB](../internal/acb/acb.go)。兼容扩展须可缺省，修改既有约定前由三位负责人共同确认。
- 当前兼容扩展包括 ACB 的 `workdir`、`cmdline`，以及任务请求的 `program`、`workdir`、`est`、`timeout_s`。`READY → FAILED` 用于启动后崩溃，`READY → WAITING` 用于阻塞收信，状态变更经生命周期模块校验。此处补记当前基线，三方签核待确认。

## 2026-12-10 实验统一关掉模型的思考模式（#9）

- **正式实验（E2、E5，以及场景一、二的真模型运行）一律不开思考模式。** 3090 上的 Qwen3-8B 默认先写一大段 `<think>…</think>`：12.03 真模型复验时，场景二的报告里混进了思考过程，输出 token 大头都是思考；思考段进历史以后还会打乱稳定前缀，E2 的 token 和命中率会被它主导，比不出上下文机制的差别。
- **做法**：后端配置加 `extra_body`，原样并进请求体，`configs/dev.yaml` 的 vllm 后端写 `chat_template_kwargs: {enable_thinking: false}`。B0 读同一项、发一样的请求体，保证对照公平。`extra_body` 不能覆盖 model、messages 这些标准字段，写了启动时报错。
- **兜底**：后端没关掉、仍回了完整的思考块时，网关和 B0 都在返回值和历史里去掉它，工具调用照常解析。
- 第 10 章「实验设置」写明：模型为 Qwen3-8B-AWQ（vLLM 0.8.5.post1），关闭思考模式，temperature 0。

## 2026-12-10 场景二的题面带上预设子问题（E2 成功率口径）

- **分析问题后面附上任务预设的子问题**，写成「需要回答的几个方面（每一项都要算出具体数字）」。天枢版和 B0 都用 `scenarios/data/roles.py` 的 `question_text` 生成，一字不差。成功率仍按全部预设数字判。
- **原因**：E2 的假设是「逐项降低 token 和费用，不降低成功率」，成功率要有区分度。12.10 真模型复验时两边都是 1/5，算出来的数都对，失败全是因为模型自己拆的子问题和评分预设的对不上，有几个数没人算。这量的是「拆得巧不巧」，和上下文机制无关，会淹没各档之间的差别。
- **代价**：Coordinator「怎么拆」不再被考到，它仍负责把这几个方面分派给几个 Analyst。第 9 章写明：E2 量的是上下文机制，拆题质量不在范围内，所以题面给全。
- 不选的两个做法：成功率只作参考（那句假设就证明不了）；按模型自己拆的子问题判或让大模型当裁判（每次标准不同，档与档之间没法比，裁判还会引入新的噪声）。

## 2026-12-10 工具说明加一句收尾（#12）

- **现象**：真模型（Qwen3-8B，思考已关）在 `tool_loop` 里按要求调完 list_dir、read_file、grep 以后，不给最终回复，原样再调 grep，到步数上限。
- **原以为**是历史里的工具调用按文本约定存、没用 OpenAI 原生 `tool_calls` 和 `role: tool` 消息。12.10 用同一段对话对比：两种历史格式下模型都原样再调 grep（temperature 0 一次、0.7 十次，全部如此），这个猜测**不成立**。
- **真正的原因**是网关每次附在消息最后的工具说明（「需要调用工具时……只回复一个 JSON 对象」）：去掉它，或在里面加一句让它收尾的话，两种历史格式都是 11 次全部收尾。
- **措辞要试**：第一版写「要求的工具都已用过、信息已经够了时，不要再调用工具」，真实运行里模型调完两个工具就觉得「信息够了」，跳过了第三个（没有角色系统提示时 7 次里 2 次）。最后用的是「任务里写明了要用哪些工具时，按顺序逐个调用，一个都不要跳过；都调用过以后，不要再调用工具，直接回复正文」：有、无角色提示两种情况下，调完 1、2 个工具都继续调下一个，调完 3 个都收尾（各 7 次，全部正确）。
- **做法**：加这一句。去掉说明会让不支持原生工具调用的后端（只能靠文本约定）不知道怎么调工具。网关和 B0 的说明照旧一字不差。历史格式不改。改完以后 `bench/accept/tool_loop.py --backend vllm` 第一次在真模型上通过（SDK、LangGraph 都是 3 步收尾）。

## 待定

- [ ] 接口冻结基线三方签核：变化清单和签核表见 [2026-12-11-接口冻结签核](notes/2026-12-11-接口冻结签核.md)，12.13 前签
- [ ] SQLite 驱动：刘金河
- [x] 场景一的任务格式：安南，2026-11-18 定稿，见 `scenarios/swe/README.md`
