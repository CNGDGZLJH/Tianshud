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

## 2026-11-29 场景一的四个角色和 5 个任务（安南）

规划书没有写到、这次自己定的：

- **被修的库**：humanize 4.12.3（MIT）和 toolz 1.0.0（BSD 3-Clause），纯 Python、没有依赖、导入快。快照只留包本身，去掉翻译和自带测试；`repos/` 排除在 ruff 之外，保持原样。
- **角色怎么分工、怎么通信**：Planner 由任务启动，派生另外三个；派活、交接、打回都走信箱（7.1 节表 7.1 的用法），队伍名单放黑板 `swe-team-<Planner ID>`（键里不能有 `/`，路由 `{key}` 只匹配一段）。子 Agent 收到 `kind=notify`、正文以「收工」开头的消息就退出，Planner 再 `wait` 回收。Reviewer 最多打回 3 次。
- **Agent 不知道库在哪**：工具的路径一律相对库的根目录，库的位置由 `POST /v1/tasks` 的 `workdir` 告诉 tianshud（新加字段，待三人同意），子 Agent 继承父 Agent 的。
- **模拟服务的剧本按规则选回复**：每个角色一个文件，按「【角色：…】」「【任务：…】」标记匹配，第几条回复由视图里 assistant 消息的条数决定；这要求 tianshud 把模型回复追加进 Agent 的视图。原来按全局顺序给回复的数组剧本照旧能用。
- **工具调用的回复格式**：和 `an/gateway` 对齐前，回复是 JSON `{"tool": 名字, "args": {...}}` 时视为工具调用。
- **SDK 的通信接口**：照第 7 章的名字加在 `Agent` 上：`send`、`recv`（超时返回 `None`）、`publish`、`subscribe`、`board(key)` 的 `get`/`cas`（冲突抛 `BoardConflictError`，带当前版本）；`wait` 加 `timeout_s`。
- **run.py 的输出**：列名照 `bench/collect.py` 的 `COLUMNS`，末尾加 `task`、`n_agents` 两列（collect 会把多的列放到最后）；`cost_cny`、`p95_latency_ms` 先留空，等网关记账和事件流接上。

## 待定

- [ ] 内核路线（一、二、三）：刘金河，11 月 20 日前定（规划书 2.3 节）
- [ ] SQLite 驱动：刘金河
- [x] 场景一的任务格式：安南，2026-11-18 定稿，见 `scenarios/swe/README.md`
