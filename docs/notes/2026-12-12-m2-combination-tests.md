# M2 组合验收（2026-12-12）

M2 的判据是「调度双轨 + 容错隔离 + 通信完善 + 组合验证」。前三条各有单测与真机
验收，缺的是第四条：**把这些能力装在一起跑**。这份记录补的就是这一条，代码在
`cmd/tianshud/m2_combine_itest_test.go`（`linux && itest` 标签，需要 root）。

## 三条用例覆盖什么

| 用例 | 装在一起的能力 | 断言要点 |
|---|---|---|
| `TestM2CombinationContextBusRecovery` | 第 3 章生命周期、第 6 章上下文、第 7 章通信、`store` 持久化、daemon 重启收养 | 计划者建段、派生 coder（fork 按引用继承）、发带句柄的消息；coder 视图里有继承段且能读回原文；不继承视图的子 Agent 读同一段 403；黑板 CAS 0→1→2，旧版本 409 并带回当前版本；信箱 64 条填满后第 65 条 429；重启后原进程被收养（pid 不变）、未投递消息仍能取到 |
| `TestM2CombinationFaultSupervision` | 第 3 章监督树、第 4 章准入与任务超时、cgroup 冻结 | 外部 `kill -9` → 监督者重启（`restarts>=1`、pid 变）；外部写 `cgroup.freeze` → 识别为 hang（`FAILED/hang`）→ 再重启；`timeout_s=2` 的作业超时后任务 FAILED、Agent `EXITED/timeout`；旁观 Agent 全程 `pid` 不变、`restarts=0` |
| `TestM2CombinationL1Sandbox` | 第 5 章 L1 沙箱、执行前快照与回滚 | 工作目录可写；`/etc/shadow`、工作目录外的宿主探针、`fs.never` 的 `.env` 都读不到；`rm -f *.txt` 删掉多数文件后自动回滚，宿主文件恢复；`RunWithSnapshot` 的句柄可显式 `Rollback` |

Agent 侧不是假的：脚本用仓库里的 Python SDK（`sdk/python`），经真实 Unix socket
调用 HTTP 接口，所以对端身份校验（`SO_PEERPIDFD` 对 `/proc/<pid>/cgroup`）、
上下文 `MayMap` 授权、信箱背压都是真路径。测试进程本身是 root 且不在 `tianshu/`
cgroup 里，走的是 `api/bus.go` 的 root 旁路，只用于从外面观测与注入。

## 怎么跑

```bash
# 单独跑
sudo go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestM2'

# 非 root 也能跑沙箱那条（其余两条会 skip）
go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestM2CombinationL1Sandbox'
```

`scripts/freeze-check.sh` 的 `itest` 项是 `go test -tags itest ./...`，所以 12.13
全量冻结检查会自动带上这三条，不需要改脚本。

## 不覆盖什么（别在报告里写成已覆盖）

- **L3 microVM**：冷启动、金快照、快照池、`rm -rf /` 回滚由
  `internal/sandbox` 的 `TestVMPoolL3` 与 `scripts/l3-accept.py` 覆盖；本机没有
  Firecracker 的 guest 内核与 rootfs，这两项按 SKIP 记录。
- **PSI 真实压力**：由 `TestCloseoutRealPSI`（root，stress-ng 打满 root cgroup）
  覆盖；组合用例里没有重复造压力，因为会显著拉长 itest。
- **工具 cgroup 的 OOM 隔离**：由 `TestFaultOOMThenCrash`、
  `TestCloseoutMailboxFanout` 等覆盖；组合用例只验「任务超时连带回收」。
- **无进展 hang**（进程活着但永远等消息）：仍未检测，靠任务超时兜底；与第 3 章
  局限一致，不要宣称「任何卡死都能自动发现」。
- **恢复边界**：消息取出即确认、检查点只回 ACB 步号、上下文段与接收授权在内存；
  组合用例只验证「未取出的消息能恢复」，取到一半崩溃的语义没有变好。

## 排查记录：重启后新进程“出生即死”（2026-12-11）

故障用例第一次真机运行时，外部 kill 之后每一代重启都在 6 ms 内以 `code=-1`（`signal: killed`）退出，
`memory.events` 的 `oom_kill` 计数始终为 0，日志里也只有**一次** `cgroup.kill`。

根因在**内核**，不是 tianshud 的逻辑。`kernel/cgroup/cgroup.c`：

- `cgroup_css_set_fork()` 第 6738 行读 `kill_seq`：CLONE_INTO_CGROUP 时 `kargs->cgrp` 尚未赋值
  （要到第 6803 行才 `kargs->cgrp = dst_cgrp`），于是读成**父组**（daemon 所在组）的值；
- `cgroup_post_fork()` 第 6937 / 6976 行却拿**目标组**（Agent 的 cgroup）的值来比。

两个组都没被 kill 过时都是 0，相安无事；Agent 的 cgroup 一旦被 `cgroup.kill` 写过（`kill_seq` 变 1），
之后 fork 进去的子进程就会在 `cgroup_post_fork` 里被内核立刻 SIGKILL——永久生效，重建进程也救不回来。

修法（`internal/lifecycle/lifecycle.go` 的 `Restart`）：重启不沿用旧 cgroup，
`cg.Remove(id)` 清空并删除、`cg.Create(id)` 重建，新组 `kill_seq` 归零；
再按 `ACB.Quota` 重填 `cpu.weight`、`memory.high/max`、`pids.max`。
顺带覆盖 `rest_for_one` 里“兄弟被 Kill 后再重启”的同一条路径。
修复后 `TestM2CombinationFaultSupervision` 通过：kill → 重启 → 外部冻结 → `FAILED(hang)` → 再重启，
旁观者全程不受影响。

复现与验证命令（root）：

```bash
sudo rm -rf /sys/fs/cgroup/tianshu-bench-* 2>/dev/null
sudo env TIANSHU_M1_TRACE=1 go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestM2'
```
