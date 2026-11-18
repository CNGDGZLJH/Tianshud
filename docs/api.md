# tianshud 接口文档

> **状态：待冻结**（11 月 20 日冻结，之后只能加接口、加字段，不能改名、不能删；确实要改，三个人都同意再改）。
> 负责人：刘金河。路由表以 `internal/api/server.go` 里的 `Routes` 为准，本文件和它保持一致。

## 传输

- 监听 Unix socket：正式部署 `/run/tianshu/tianshud.sock`，开发配置 `run/tianshud.sock`；环境变量 `TIANSHU_SOCK` 优先。
- 协议：HTTP 加 JSON；事件流用 SSE。
- 每个请求都要带 `X-Agent-Id` 头（`/v1/health` 除外）。`tianshud` 用 `SO_PEERCRED` 拿到对端进程号，核对它确实属于这个 Agent 的 cgroup，防止一个 Agent 冒充另一个（“陷入”检查）。
- 错误统一返回 `{"error": "说明", "path": "方法 路径"}`；还没实现的接口返回 **501**。

## 接口（规划书表 2.1）

| 方法 | 路径 | 作用 | 负责 |
|---|---|---|---|
| GET | `/v1/health` | 健康检查，返回 `{"ok": true, "version": ...}` | 刘金河 |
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

## 数据结构

- ACB：`internal/acb/acb.go`（JSON 字段名就是结构体 tag）
- 任务：`internal/sched/task.go`
- 消息：`internal/bus/bus.go` 的 `Message`
- 上下文段与视图：`internal/ctxmgr/ctxmgr.go`
- 事件：`internal/obs/obs.go` 的 `Event`

TODO（各负责人，冻结前）：给每个接口补上请求体和响应体的示例。
