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

## 2026-12-03 网关的缓存亲和与 KV 准入（安南）

规划书 6.6 节、4.6 节第 3 条，第 3 周的两项 P1。书上没写细、这次自己定的：

- **前缀指纹按拼好的消息算**：取发给后端的前 3 条消息（角色加正文）的 SHA-256 前 16 位，不用视图里段 ID 的顺序。后端的前缀缓存认的是实际发出去的前缀，这样和上下文管理器怎么排序无关；稳定前缀布局下前 3 条是系统提示、共享段、任务，同一组 Agent 的指纹相同。`Request.Prefix` 只做记录。
- **出队怎么亲和**：每个后端记最近放行的 8 个指纹（vLLM 的前缀缓存按 LRU 淘汰，太久的多半已被挤掉）。和队头优先级相差小于 `affinity_window` 的请求里，先发指纹最近被服务过的；`affinity_window: 1` 表示只在同优先级里亲和，`0` 关闭（E2 消融用）。亲和挑的请求放不下（令牌桶、KV 准入）就退回队头；一个队头最多被越过 4 次，之后不再越过它。
- **实例**：配置里 `group` 相同的后端当作同一模型的几个实例，请求发到最近服务过它指纹的实例，没有就发到排队加推理最少的；现在只有一台 3090，`group` 先不配，留给 E2、E8 多实例时用。
- **KV 准入**：`kv_capacity_tokens` 配了才检查，在推理的请求预估 token 加上新请求不超过容量的 `kv_ratio`（默认 0.9）；后端空闲时一律放行，比容量还大的请求不会永远等。vLLM 的容量随 `--gpu-memory-utilization` 变，开发配置里写的是 0.6 时的 48,752。和刘金河五维资源向量里的 `kv` 维的对接（准入在调度器还是网关算）还要三人定，现在只在网关里做。
- **记录**：`llm.call` 事件多了 `prefix`（指纹）、`warm`（指纹在最近服务过的里面）、`jumped`（因亲和插队）三项；`Gateway.Stats()` 给每个后端的放行数、热的次数、插队次数，E2 的「加缓存亲和」一档用它们解释命中率的变化。
- 原来留的空接口 `gateway.Affinity` 没有调用方，删掉，换成上面的实现。

## 待定

- [ ] 内核路线（一、二、三）：刘金河，11 月 20 日前定（规划书 2.3 节）
- [ ] SQLite 驱动：刘金河
- [x] 场景一的任务格式：安南，2026-11-18 定稿，见 `scenarios/swe/README.md`
