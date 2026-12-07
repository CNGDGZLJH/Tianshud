# 第 3 章 Agent 抽象与生命周期

天枢把 Agent 作为独立进程管理。守护进程通过 Unix socket 接收创建与控制请求，为 Agent 建立 cgroup v2，并在 SQLite 中保存 Agent 控制块（ACB）与迁移记录。进程提供内核可调度的执行实体，cgroup 提供资源计量和控制边界，ACB 保存跨请求和守护进程重启所需的逻辑身份。若只记录 PID，PID 复用后无法仅凭该值识别原 Agent，父子关系和任务归属也无处保存。

| ACB 信息 | 作用 |
| --- | --- |
| `id`、`parent`、`task_id` | 稳定身份、监督树与任务关联 |
| `pid`、`cgroup`、`quota`、`usage` | 进程定位、资源上限及累计用量 |
| `ctx_view`、`policy`、`mailbox` | 上下文、能力表和消息入口的关联 |
| `state`、`restarts`、`exit_reason` | 状态观测、重启预算及退出归因 |
| `cmdline`、`workdir`、`step` | 重新启动程序与定位工作目录和检查点 |

生命周期统一校验状态迁移。创建后进入 READY，模型与工具调用由运行时记录为 THINKING 和 ACTING，阻塞收信进入 WAITING。挂起冻结 cgroup，恢复后回到 READY。监督树按失败窗口控制重启次数，耗尽预算后交给上级处理。OOM 归因比较本次进程代际的 cgroup OOM 计数增量，避免把历史 OOM 归到当前崩溃。任务截止后终止 Agent 并等待退出。

守护进程启动时读取持久化状态，核对进程与 cgroup，恢复任务表并重新关联根 Agent。退出记录用于识别被接管进程的正常退出。该机制覆盖主机在线时守护进程重启的验收场景。主机重启后的进程续跑依赖更高层的检查点及重建机制。

实现与证据见 [ACB](../internal/acb/acb.go)、[生命周期](../internal/lifecycle/lifecycle.go)、[监督树](../internal/lifecycle/supervisor/supervisor.go) 和 [第 2 周运行时验证](notes/w2-runtime-verification.md)。
