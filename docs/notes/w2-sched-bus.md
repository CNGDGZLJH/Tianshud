# W2 调度落地与通信总线（第 4 章 4.5/4.7、第 7 章）

负责人：刘金河。对应规划书第 2 周（11.30–12.06，M2）刘金河任务里的
“准入控制和 PSI 反馈、CgroupEnforcer（4 章步骤 3、4）”与“通信总线全部（7 章）”。

## 1. PSI 内存压力反馈（internal/sched/psi.go）

tianshud 每秒读 `/sys/fs/cgroup/tianshu/memory.pressure` 的 `some avg10`，
按规划书 4.5 的三档阈值动作：

| some avg10 | 动作 |
|---|---|
| ≥ 10% | 暂停准入新任务；把 WAITING 的 Agent 降到后台类 |
| ≥ 30% | 挑优先级最低的 Agent 挂起（进程冻结 / microVM 快照），直到回落 |
| < 5% | 按优先级逐个恢复 |

实现要点：
- `ParsePressure` / `ReadPressure` 解析 `some avg10=… avg60=… avg300=… total=…` 与 `full …`。
- `PressureGate` 带**迟滞**：5%..10% 之间维持上一档，避免阈值附近抖动。
  `Update(avg10)` 返回 `Decision{AdmitAllowed, DemoteWaiting, Suspend, Resume, Level}`，
  `Suspend`/`Resume` 是边沿触发（进/出档位时才 true）。
- `Sched.SetAdmitGate(g.AdmitAllowed)` 把门接进准入：`Admit()` 顶部若门返回 false
  直接返回 nil（已在跑的任务不受影响）。nil 门默认放行，不改变第 1 周行为。

为什么用 PSI 而不是“剩余内存”：剩余内存少不代表有压力（可能都是页缓存），
PSI 直接量“有人在等内存而停顿”的时间比例（cgroup v2 每组都有 cpu/memory/io.pressure）。

## 2. CgroupEnforcer（internal/sched/enforcer_cgroup.go，代码 4.2）

内核不支持 sched_ext 时的路线三：把调度类别翻译成 `cpu.weight`。

```go
CgroupEnforcer{Weights: [3]int{800, 100, 10}} // Critical/Normal/Background
SetClass(cgroupPath, c) → 写 cgroupPath/cpu.weight
```

- `cpu.weight` 合法范围 1..10000，越界或未知类别报错。
- `Forget` 空操作：cpu.weight 随 cgroup 目录消失，无内核映射需清理。
- 与 `NoopEnforcer`、（第 3 周的）`ScxEnforcer` 共用 `Enforcer` 接口，换路线只改一个文件。

## 3. 通信总线（internal/bus，第 7 章）

`MemBus` 实现骨架 `Bus` 接口，三种原语：

- **信箱**（点对点）：每 Agent 一个容量 `MailboxCap=64` 的有界队列；`Send` 满返回
  `ErrBusy`（背压，由发送方决定等待或换人，不无限堆积）。
- **发布订阅**：按主题维护订阅者集合，`Publish` 给每个订阅者信箱投一份（只复制消息头，
  `Refs` 是上下文段 ID，不复制正文，7.2）；订阅者信箱满则跳过（多播尽力而为）。
- **黑板**：`map[string]Entry{Value, Version}`，`BoardCAS(key, expectVersion, value)`
  版本不匹配返回 `ErrVersion` + 当前版本；键不存在当前版本视为 0。

等待语义（7.3，框架做不到的一点）：`Recv(ctx, agent)` 阻塞前调 `onWait(agent)`、
唤醒后调 `onWake(agent)`，由 lifecycle 注入把 ACB 从 THINKING→WAITING→READY，
等待中的 Agent 不占 CPU（不是轮询）。

持久化（7.4）：可选 `Log` 接口，`StoreLog` 接到 SQLite `messages` 表
（`internal/store/messages.go`）。每条消息**投递前先落盘**，投递成功标记 delivered；
`NewMemBus(WithLog(...))` 重启时把未投递消息重新入队。

### 验收对照（规划书 7.6）
- 容量 64 连发 100 → 后 36 条 `ErrBusy`：`TestBackpressure`。
- 100 goroutine 并发 send/recv 不丢不重：`TestConcurrentSendRecv`（`-race` 通过）。
- 重启后未投递仍可收：`TestPersistenceRestart`。
- 阻塞 recv 被 send 唤醒、ctx 取消触发 wait/wake 回调：`TestRecvWakesOnSend`/`TestRecvCancelAndHooks`。
- 句柄传递的 ctxmgr.Map 与权限检查、省字节统计：依赖安南 ctxmgr，留到联调（场景一）。

## 4. tianshud 接线（3 章步骤 8，待 lifecycle/apicmd 合并后）

daemon 主循环每秒：
```go
p, err := sched.ReadPressure(filepath.Join(cgRoot, "memory.pressure"))
if err == nil {
    d := gate.Update(p.SomeAvg10)
    // d.DemoteWaiting → 对 WAITING Agent 调 enforcer.SetClass(path, Background)
    // d.Suspend       → 挑最低优先级 Agent 调 lifecycle.Suspend
    // d.Resume        → 按优先级 lifecycle.Resume
}
sc.SetAdmitGate(gate.AdmitAllowed) // 启动时接一次
```
总线把 `WithWaitHooks(lc.Waiting, lc.Wake)` 注入，`/v1/bus/*` 路由接 `MemBus`。
这部分依赖 lifecycle（监督树/Recover）与 api/cmd，先合第 1 周收尾的两个 MR 再接。

## 5. 验证

`/tmp/verify-repo`（main a657330）叠上本批改动：
`go build ./...`、`go test -race ./internal/bus/... ./internal/sched/... ./internal/store/...`、
`go vet ./...`、`gofmt -l` 全绿；全仓 `go test ./...` 通过。golangci-lint 由 `make check` 在真机跑。