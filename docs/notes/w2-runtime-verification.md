# 第 2 周运行时验收记录

分支 `ljh/w2-core`，基线 `09e2737`。负责范围为监督树与恢复、PSI 准入与权重、Agent 间通信。

## 本地复现

```bash
make check
go vet -tags itest ./...
go test -race ./cmd/tianshud ./internal/{api,bus,ctxmgr,lifecycle,store}
git diff --check
```

以上检查已通过，Python 37 项通过，golangci-lint 0 issues。

- `TestRejectedAndMulticastRecovery` 填满信箱后验证被拒消息不进入恢复队列，两个订阅者分别确认，多播中尚未确认的一份可从 SQLite 恢复。
- `TestBusGrantsOnlyReceivedRefs` 通过 HTTP 接口验证发送者身份、收信前后的映射权限、跨信箱读取和第三方映射拒绝。
- `TestWakeRestoresQuotaWeight` 验证唤醒时还原 Agent 原始 CPU 权重。`TestFeedbackResumeOnRecover` 检查反馈环只解冻自身挂起的 Agent。
- 监督器使用窗口内的失败次数判断重启上限，重启前将最近检查点的步号写回 ACB。恢复时读取 cgroup 出错会返回错误，已消失的非终态 Agent 记为 orphan。

## 真机复验

```bash
sudo make itest
sudo go test -tags itest -count=1 -v ./internal/lifecycle/... ./internal/cgroup
```

本轮非 root。真机记录应保留 PASS/SKIP 明细。PSI 当前证据来自注入压力样本的测试，尚需在 cgroup 执行器模式记录真实 memory.pressure、cpu.weight 与冻结变化。

## 恢复边界

消息取出时确认投递，进程在处理完成前崩溃仍需应用层确认与重试。检查点目前恢复 ACB 步号。上下文内容及接收授权仍在内存中，句柄跨 daemon 重启的使用取决于上下文组件恢复对应段。团队 M2 另需验证场景、沙箱、快照与上下文组件的组合。
