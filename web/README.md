# 观测面板（规划书 8.7 节）

一个页面，四个视图，经 SSE 实时刷新：

1. **Agent 列表**：状态、优先级、任务、沙箱级别、CPU 权重、CPU 时间、内存峰值、输入与输出 token、前缀缓存命中率、模型调用和工具调用次数、重启次数。状态一变，那一行闪一下。
2. **任务 DAG**：节点颜色是任务状态；粗线是关键路径（沿依赖边、按 `est` 加权的最长路径）；虚线弧是派生关系（父任务）。
3. **时间线**：每个 Agent 一行，思考、执行工具、等待等状态用不同颜色；圆点是模型调用，菱形是工具调用（红色是被拒或失败）。鼠标停在上面看详情。
4. **安全面板**：拦截记录（`policy.deny` 和结果为 `denied` 的工具调用），以及待审批请求和同意、拒绝按钮。

浏览器连不上 Unix socket，所以页面由 `tools/webpanel.py` 提供：它从 tianshud 读数据，拼成快照，经 `/api/events` 推给页面。它只用 Python 标准库，页面也不依赖外部库，离线可用。

## 用法

```bash
# 看演示数据（不连 tianshud，场景一的流程循环播放），打开 http://127.0.0.1:8088/
make web DEMO=1

# 连本机的 tianshud。tianshud 只接受 root 和 Agent 进程，所以要 sudo
make web                     # 等于 sudo python3 tools/webpanel.py --socket /run/tianshu/tianshud.sock
make web SOCK=run/tianshud.sock WEB_PORT=9000
```

默认只监听 127.0.0.1。在别的机器上看，用 `ssh -L 8088:127.0.0.1:8088 <开发机>` 转过来。

## 数据从哪里来

| 视图 | 实时模式的数据来源 | 刷新 |
|---|---|---|
| Agent 列表 | `GET /v1/agents` | 每秒轮询，有变化才推 |
| 任务 DAG | `GET /v1/tasks` | 每秒轮询 |
| 时间线的色块 | `GET /v1/agents/{id}/transitions`（Agent 的 `updated` 变了才重拉） | 每秒轮询 |
| 时间线的刻度、安全面板 | `GET /v1/events`，以运维身份订阅全部事件 | 实时 |
| 待审批 | 还没有接口 | — |

tianshud 还缺、面板先空着的东西，页面顶上会原样列出来：

- **状态转换事件**：lifecycle 转换时没有发事件，时间线靠轮询，最多晚 1 秒。以后 `lifecycle.Transit` 发一条 `agent.state` 事件（`data` 里放 `from`、`to`、`reason`），面板收到就立刻刷新。
- **审批接口**（8.4 节，P2，王浩）：需要一条 `approval.request` 事件（`data` 里放 `id`、`role`、`tool`、`reason`）和一个 `POST /v1/approvals/{id}`（`{"decision": "approve" | "reject"}`）。面板这边的按钮和 `POST /api/approvals/{id}` 已经按这个格式写好，演示模式里能点；实时模式现在返回 501。
- **eBPF 内核事件**（8.7 节，王浩第 3 周）：进程、文件、网络、OOM 事件来了以后，按 `agent` 字段挂到时间线上。

## 接口

| 路径 | 说明 |
|---|---|
| `GET /` | 页面（`web/index.html`、`app.js`、`style.css`） |
| `GET /api/snapshot` | 一份完整快照：`mode`（`live` 或 `demo`）、`now`、`t0`、`agents`、`dag`（`nodes`、`edges`、`critical`）、`timeline`、`security`（`denials`、`approvals`）、`missing` |
| `GET /api/events` | SSE：连上先推一份 `snapshot` 和最近 200 条 `event`；之后快照有变化推 `snapshot`，tianshud 来一条事件推一条 `event`；15 秒没动静发一行注释保活 |
| `POST /api/approvals/{id}` | `{"decision": "approve" \| "reject"}`；实时模式 501 |

测试在 `tools/tests/test_webpanel.py`（关键路径、时间线分段、演示数据、连假 tianshud 的实时模式、HTTP 与 SSE）。
