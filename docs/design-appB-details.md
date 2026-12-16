# 附录 B 实现与验收明细

正文里只给结论，下面四张表是对应的明细。

## B.1 代码规模（按模块）

**表 B.1 代码规模**（按模块，只算程序代码，单位：行；main `e94ce02`，统计口径见第 9 章 9.1 节）

| 模块 | 代码 | 测试 | 对应章节 |
|---|---|---|---|
| `internal/sandbox` | 2,397 | 1,811 | 第 5 章：L1 bwrap、seccomp、L3 Firecracker、快照池、检查点 |
| `internal/obs` | 1,197 | 572 | 第 8 章：事件、任务树、审计哈希链、eBPF 桥 |
| `internal/api` | 1,189 | 1,252 | HTTP 接口（Unix 套接字） |
| `internal/ctxmgr` | 1,099 | 629 | 第 6 章：段、视图、换出、压缩、回收 |
| `cmd/tianshud` | 1,064 | 2,064 | 守护进程主程序；真机集成测试 `TestCloseout*` 在这里 |
| `internal/gateway` | 974 | 830 | 第 6 章：模型网关、缓存亲和、KV 准入、重试熔断 |
| `internal/lifecycle` | 957 | 748 | 第 3 章：生命周期、监督树、崩溃恢复 |
| `internal/sched` | 818 | 567 | 第 4 章：两级调度、准入、PSI、执行器 |
| `cmd/tsctl`、`cmd/tsbpf` | 968 | 197 | 命令行、eBPF 加载工具 |
| `guest/`（tsagent、协议） | 638 | 295 | microVM 里的 PID 1 和宿主之间的 vsock 协议 |
| `internal/policy` | 530 | 824 | 第 8 章：能力表、工具执行器 |
| `internal/store` | 317 | 241 | SQLite 持久化（ACB、迁移、检查点） |
| `internal/bus` | 290 | 328 | 第 7 章：信箱、发布订阅、黑板 |
| `internal/cgroup`、`acb`、`config`、`version` | 422 | 208 | cgroup v2 封装、ACB 定义、配置 |
| `bpf/` | 514 | — | LSM、观测探针、sched_ext 策略和加载器 |
| `bench/` | 4,335 | 317 | 第 10 章的实验驱动、汇总、出图 |
| `scenarios/` | 2,708 | 1,175 | 场景一、二、三和 B0 对照 |
| `tools/` | 1,403 | 573 | 模拟模型服务、观测面板后端、攻防演示、LLM 生成策略 |
| `scripts/` | 1,302 | — | 验收和环境脚本 |
| `adapters/`、`sdk/` | 770 | 588 | LangGraph、AutoGen 适配器和 Python SDK |
| `web/` | 559 | — | 面板前端 |
| `docs/`（排版、出图脚本） | 1,697 | — | 设计文档排版、PPT 出图 |

## B.2 openEuler 24.03 SP3 上的其他差异

**表 B.2 发行版差异和处理办法**（`docs/notes/2026-11-18-openeuler-虚拟机.md`、`docs/env.md`）

| 差异 | 处理 |
|---|---|
| 自带 Go 1.21.4，低于仓库要求的 1.22（`UseCgroupFD` 要 1.22） | 装 Go 1.27.4 到 `/usr/local/go` |
| 没有 `patch` 命令 | 仓库脚本里需要打补丁的地方一律用 `git apply` |
| 清华 PyPI 镜像在虚拟机里返回 403 | `make setup` 默认改用华为云镜像 |
| 官方 dnf 源慢 | 换成华为云镜像 |
| `bpftool` 在 `/usr/sbin`，普通用户 PATH 里没有 | Makefile 用 `command -v bpftool \|\| echo /usr/sbin/bpftool` 兜底 |
| 官方镜像 root 默认密码公开、磁盘只有 40 GB | 装好公钥后关密码登录；`qemu-img resize` 加在线扩分区 |

## B.3 功能冻结检查的 17 项

**表 B.3 功能冻结检查**（`scripts/freeze-check.sh`；12.10 在 openEuler 上全部 PASS，`docs/notes/2026-12-13-功能冻结检查.md`）

| # | 项 | 章 | 内容 |
|---|---|---|---|
| 1 | live-ch3-ch7 | 3、7 | 起独立 tianshud 现场实测：spawn、suspend/resume、kill 进程树、重启 3 次后停、kill -9 守护进程后 ps 一致、信箱背压、重启后投递、acb 单元测试 |
| 2 | itest | 3–8 | 带 `itest` 标签的全部 Go 测试（bwrap、eBPF、Firecracker 打开） |
| 3 | m1-all | 场景 | 场景一全部 20 个任务在真 tianshud 上跑完 |
| 4–5 | data-accept、data-verify | 场景 | 场景二 5 个任务，原剧本和“数字由 Analyst 真算”剧本 |
| 6 | ch6 | 6 | 第 6 章 5 条验收（共享、稳定前缀、存根、预算、403） |
| 7 | bash-l1 | 5 | L1 里读私钥、联网、mount 被拒；`rm -rf` 后回滚 |
| 8 | chaos | 5 | `tsctl chaos` 六种注入，其他 Agent 正常完成 |
| 9 | l3 | 5 | microVM 里跑命令、快照池、`rm -rf /` 后回滚 |
| 10 | l3-pool | 5 | 快照池开着时连续 20 个 L3 沙箱不冷启动 |
| 11 | audit | 8 | 五份能力表启动时校验；越权工具被拒并进审计 |
| 12 | bpf | 8 | 关掉第二层时 eBPF LSM 仍挡住读 `~/.ssh` |
| 13 | trace | 8 | 运行时事件和内核事件串成任务树 |
| 14–15 | attack-xread、attack-inject | 8 | 攻防演示：越权读、提示词注入 |
| 16 | tool-loop | 6 | 模型驱动的工具循环（SDK、LangGraph） |
| 17 | adapters | 场景 | LangGraph、AutoGen 适配器 |

## B.4 功能验证

**表 B.4 各模块的功能验证**（出处是各 MR 的验证记录）

| 模块 | 验证内容 | 测试或记录 | 出处 |
|---|---|---|---|
| 上下文 | 五个 Agent 共用仓库说明时 `blobs/` 里只有一份，引用计数是 5 | `TestFiveAgentsShareOneBlob` | !21 |
| 上下文 | 三个角色的 prompt 前两条相同（稳定前缀） | `TestAssembleStablePrefix` | !21 |
| 上下文 | 50 KB 测试日志在视图里只有存根，`ctx_read` 能读到失败的那一行，别的 Agent 读不到 | `TestSwapOutAndCtxRead`、`TestSwapOutThroughAPI` | !21 |
| 上下文 | 8K 预算跑 40 步，每一步压缩后都不超预算，系统提示和任务始终在最前 | `TestFitKeepsFortyStepsWithinBudget` | !26 |
| 网关 | 亲和打开后同优先级热前缀先发；队头最多被越过 4 次；KV 不够时后来的请求等待 | `internal/gateway/affinity_test.go` | !22 |
| 通信 | 信箱满时拒绝且不落盘；多播部分确认后重启能恢复；收信前后句柄映射权限 | `TestRejectedAndMulticastRecovery`、`TestBusGrantsOnlyReceivedRefs` | !19 |
| 调度 | 唤醒时还原原始 CPU 权重；反馈环只解冻自己挂起的 Agent | `TestWakeRestoresQuotaWeight`、`TestFeedbackResumeOnRecover` | !19 |
| 沙箱 | 内存超限 OOM 计数 +1、手动 kill +0；bubblewrap 里 `grep` 行号正确 | 实测、`tools/chaos.py` | !18 |
| 观测 | 运维订阅事件流；非 root 和 Agent 进程 403 | `TestOperatorEventStream` | !23 |
| 场景 | 场景二 5 个任务在真 tianshud 上全部跑通 | 虚拟机实测 | !29 |
| 适配 | LangGraph 图、AutoGen `AssistantAgent` 在真 tianshud 上经网关调模型 | 虚拟机实测 | !30 |
| 联调 | 场景一 5 个任务在真 tianshud 上用联调替身跑通（替身不安全、没有提交，只用来探路） | M1 联调记录 | !25 |
| 场景 | 场景一全部 20 个任务在真 tianshud（M1 受限执行器）上跑通 | `scripts/m1-accept.sh --all` | !71 |
| 调度 | 路线三：单 CPU 上 1 个关键任务对 10 个后台任务，`cpu.weight` 800/10 让关键任务从 4.41 s 缩到 0.46 s（三轮中位数） | `TestCloseoutCPUWeight` | 12.10 |
| 沙箱 | 快照池开着时连续 20 个 L3 沙箱冷启动 0 次（池命中 12、现场从快照恢复 8） | `TestVMPoolL3` | !71 |
| 生命周期、通信 | spawn、挂起恢复、杀进程树、重启 3 次后停、守护进程重启后 ps 一致；信箱 100 条 36 条背压、重启后收齐 | `scripts/freeze-check.sh` 第 3、7 章实测 | !68 |
