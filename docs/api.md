# tianshud 接口文档

> **状态：待冻结**（11 月 20 日冻结，之后只能加接口、加字段，不能改名、不能删；确实要改，三个人都同意再改）。
> 负责人：刘金河。路由表以 `internal/api/server.go` 里的 `Routes` 为准，本文件和它保持一致。

## 传输

- 监听 Unix socket `/run/tianshu/tianshud.sock`（开发配置 `configs/dev.yaml` 也用它）；环境变量 `TIANSHU_SOCK` 优先。
- 协议：HTTP 加 JSON；事件流用 SSE。
- 每个请求都要带 `X-Agent-Id` 头。`tianshud` 用 `SO_PEERCRED` 拿到对端进程号，核对它确实属于这个 Agent 的 cgroup，防止一个 Agent 冒充另一个（“陷入”检查）。
- 错误统一返回 `{"error": "说明", "path": "方法 路径"}`；还没实现的接口返回 **501**。

## 接口（规划书表 2.1）

| 方法 | 路径 | 作用 | 负责 |
|---|---|---|---|
| POST | `/v1/agents` | 创建 Agent：角色、程序、父 Agent、能力表、资源配额 | 刘金河 |
| GET | `/v1/agents/{id}` | 读 ACB | 刘金河 |
| POST | `/v1/agents/{id}/signal` | `suspend`、`resume`、`kill` | 刘金河 |
| GET | `/v1/agents/{id}/wait` | 阻塞到 Agent 结束，返回退出状态 | 刘金河 |
| POST | `/v1/agents/{id}/llm` | 模型调用（“系统调用”）：给上下文视图和新消息，返回回复 | 安南 |
| POST | `/v1/agents/{id}/tool` | 工具调用（“系统调用”）：工具名和参数，返回结果句柄 | 王浩 |
| POST | `/v1/tasks` | 提交任务或派生子任务，带依赖 | 刘金河 |
| GET | `/v1/tasks/{id}` | 任务状态 | 刘金河 |
| POST | `/v1/ctx/segments` | 新建上下文段，返回段 ID | 安南 |
| GET | `/v1/ctx/segments/{id}` | 读段内容（有权限检查） | 安南 |
| POST | `/v1/agents/{id}/ctx` | 修改 Agent 的上下文视图：映射、解除、压缩 | 安南 |
| POST | `/v1/bus/send` | 点对点消息 | 刘金河 |
| POST | `/v1/bus/publish` | 发布到主题 | 刘金河 |
| GET | `/v1/bus/recv` | 长轮询收消息 | 刘金河 |
| PUT | `/v1/board/{key}` | 黑板写，带版本号 | 刘金河 |
| GET | `/v1/board/{key}` | 黑板读 | 刘金河 |
| GET | `/v1/events` | SSE 事件流：状态转换、工具调用、资源事件 | 王浩 |

## 接口说明

### POST `/v1/agents/{id}/llm`（安南）

模型调用。只能由 Agent 自己调用（`X-Agent-Id` 和对端进程所在的 cgroup 都要对得上）。tianshud 把调用者的上下文视图拼成 messages，经模型网关排队（按后端限流、按 Agent 优先级出队）发给后端，记账后返回。

请求体（字段都可以省略）：

```json
{
  "tools": ["read_file", "bash"],
  "messages": [{"role": "user", "content": "先读 README"}],
  "backend": "mock",
  "max_tokens": 512
}
```

- `tools`：本轮可用的工具名。不为空时，网关按 OpenAI 格式把它们声明在请求的 `tools` 里（参数先声明成任意对象），并在 messages 最后附一条系统消息，说明不能用函数调用时按下面的文本格式回复。
- `messages`：新消息，先存成段追加进视图，再拼 prompt。SDK 一般不带，内容用 `ctx.append` 提前放进视图。
- `backend`：指定后端（配置 `gateway.backends` 里的名字），不写用 `gateway.default`。
- `max_tokens`：回复的最大 token 数，不写由后端决定。

响应体：

```json
{
  "text": "{\"tool\": \"read_file\", \"args\": {\"path\": \"README.md\"}}",
  "tool_call": {"name": "read_file", "args": {"path": "README.md"}},
  "usage": {"prompt_tokens": 812, "completion_tokens": 18, "total_tokens": 830,
            "prompt_cache_hit_tokens": 640, "prompt_cache_miss_tokens": 172},
  "backend": "mock"
}
```

- `text`：模型回复的原文。回复会存成历史段追加进调用者的视图。
- `tool_call`：模型要求的工具调用；模型不调用工具时为 `null`。后端返回标准 OpenAI 的 `message.tool_calls` 时（3090 上的 vLLM 开了工具调用解析、DeepSeek）直接取第一个，`arguments` 解析成 `args`，这时 `text` 可能为空。**没有原生 tool_calls 时的文本约定**（模拟服务）：整个回复（去掉首尾空白，可以包在 ```` ```json ```` 代码块里）是带非空字符串字段 `"tool"` 的 JSON 对象时，视为工具调用 `{"tool": 名字, "args": {参数}}`，`args` 省略时为 `{}`；其余都是普通文本。模拟服务的剧本按这个格式写工具调用。
- `usage`：后端返回的用量，字段名和 DeepSeek API 一致。同时累加进 ACB 的 `usage`（`prompt_tokens`、`cached_tokens`、`output_tokens`、`llm_calls`），并发一条 `llm.call` 事件（数据有 `backend`、`prompt_tokens`、`cached_tokens`、`output_tokens`、`latency_ms`、`queue_ms`，以及缓存亲和的 `prefix` 前缀指纹、`warm`、`jumped`，见 decisions.md 2026-12-03）。

错误：403 调用方不是这个 Agent；400 请求格式不对、视图为空或后端不存在；409 Agent 当前状态不能发模型调用（例如 SUSPENDED）；429 全局 token 上限（`gateway.max_tokens`）已用完；502 后端出错；501 tianshud 没装模型网关。

### 上下文段与视图（安南）

- `POST /v1/ctx/segments`：`{"role", "content", "kind"}` → `{"id", "tokens"}`。`kind` 取 `system`、`shared`、`task`、`history`、`tool`、`summary`，不写时 `role` 为 `system` 的算 `system`，其余算 `history`。`system`、`shared` 段没有属主，其余归调用方。段 ID 不是正文的哈希（见 `docs/decisions.md` 2026-12-03），不要自己算。
- `GET /v1/ctx/segments/{id}` → `{"id", "kind", "role", "content", "tokens", "taint"}`。只能读自己视图里的段，或者视图里存根换出的完整段，否则 403。
- `POST /v1/agents/{id}/ctx` → `{"version", "refs", "budget", "tokens"}`：
  - `{"op": "map" | "unmap", "refs": [...]}`：`map` 时 system、shared、task 段已经在视图里就不重复映射；
  - `{"op": "budget", "budget": N}`：改视图的 token 预算（0 不限），超了马上压缩；
  - `{"op": "compress"}`：超预算时按算法 6.1 压缩，没超什么也不做。模型调用前 tianshud 也会自动压。压缩了会发 `ctx.compressed` 事件，`data` 是 `{"before", "after", "steps", "version"}`。
- `GET /v1/agents/{id}/ctx`（表 2.1 之外加的）→ `{"agent", "version", "budget", "tokens", "blobs", "segments": [{"id", "kind", "role", "owner", "tokens", "refs", "taint", "full"}]}`，段按拼 prompt 的顺序，`full` 是存根指向的完整段。Agent 自己能看；不带 `X-Agent-Id` 的 root 客户端也能看（`tsctl ctx ID`）。
- `POST /v1/agents` 带 `parent` 时默认按引用继承父 Agent 的视图，`"inherit_ctx": false` 时不继承。
- 工具调用的回复多了 `swapped` 和 `exit_code`：`{"handle", "swapped", "exit_code"}`。命令跑完但退出码非零（测试没过、补丁打不上）时也回 200，输出（标准输出加标准错误）照样存段，`exit_code` 是命令的退出码，调用方按它判断成败；审计和 `tool.call` 事件的 `outcome` 是 `nonzero`。沙箱本身出错仍回 500，超时回 504。输出超过 2000 token 时 `swapped` 为 true，`handle` 是存根，完整内容用内置工具 `ctx_read` 按行读：`POST /v1/agents/{id}/tool` `{"name": "ctx_read", "args": {"id": 完整段 ID, "start": 1, "end": 50}}`。SDK 里是 `ctx.read(id, start, end)`。
- 工具调用多了一种拒绝：403，`code` 为 `approval_required`。只在角色能力表写了 `approve_if_tainted` 并打开污点开关时出现（默认关）：Agent 视图里有不可信段时，这些工具一律拒绝，审批入口尚未开放（第 8 章 8.6 节）。
- 任务状态多了只读字段 `mem_estimated`（可缺省）：为 true 表示 `demand.mem` 是按角色历史峰值估出来的，调用方没有声明。估计只用于准入，不写进 `memory.max`（第 4 章 4.5.3 节）。

## 数据结构

- ACB：`internal/acb/acb.go`（JSON 字段名就是结构体 tag）
- 任务：`internal/sched/dag.go` 的 `Task`
- 消息：`internal/bus/bus.go` 的 `Message`
- 上下文段与视图：`internal/ctxmgr/ctxmgr.go`
- 事件：`internal/obs/obs.go` 的 `Event`

TODO（各负责人，冻结前）：给每个接口补上请求体和响应体的示例。

### 场景一的任务启动与收信（本地实现，接口待三人确认）

`POST /v1/tasks` 接受 `program`（非空 argv 数组）和可选的绝对目录 `workdir`。任务程序按 argv 原样启动，调用方显式指定解释器。此本地宿主进程入口要求 root 对端。省略两字段保留按 `est` 模拟的行为。调度启动成功后任务返回 `agent_id`，Agent 的 ACB 返回 `task_id` 和 `workdir`。通过父 Agent 派生的子进程继承这两个值。

空信箱阻塞时，READY 或 THINKING 的 Agent 进入 WAITING。同一 Agent 的最后一个阻塞收信结束（消息到达、超时或取消）后恢复 READY。信箱已有消息时直接投递。

### GET `/v1/events`（王浩；运维订阅由安南加，观测面板用）

SSE 事件流，每帧 `id: <seq>` 加 `data: <JSON>`，JSON 是 `obs.Event`：`{"seq", "time", "kind", "agent", "data"}`。现在会发的 `kind`：`llm.call`（网关，`data` 里有 `backend`、`prompt_tokens`、`cached_tokens`、`output_tokens`、`latency_ms`、`queue_ms`、出错时的 `error`）、`tool.call` 和 `policy.deny`（工具审计，`data` 里有 `role`、`tool`、`outcome`、`reason`）。状态转换还没有事件，要看就读 `GET /v1/agents/{id}/transitions`。

两种订阅身份：

- **Agent**：带 `X-Agent-Id`，对端进程要在这个 Agent 的 cgroup 里，只收到自己的事件。
- **运维**：对端是 root、不在任何 Agent 的 cgroup（路径不含 `/tianshu/`）、请求不带 `X-Agent-Id`，收到全部 Agent 的事件。观测面板 `tools/webpanel.py` 用这种身份。判断方式和 !19 里总线接口的运维判断一致。

订阅者处理不过来时丢事件，不阻塞发布方（Agent 缓冲 32 条，运维 256 条）。
