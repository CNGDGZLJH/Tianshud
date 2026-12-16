# 天枢设计文档（大纲）

> 按评分细则组织（规划书表 11.1），安南统稿；12.16 起安南全面接管全部各章，12.17 第二阶段统稿定稿（v1.0）。正文目标 40 到 60 页，删法见 [docs/notes/2026-12-16-文档删篇幅方案.md](notes/2026-12-16-文档删篇幅方案.md)。
> 写作要求：每个设计决定都写“为什么”，最好有“如果不这样会怎样”的反例；每个性能数字都注明出处（哪个实验、哪张图）；局限性主动写。

| 章 | 内容 | 对应评分 | 执笔 |
|---|---|---|---|
| 1 概述 | 赛题理解、天枢是什么、一张总图、五条创新点、主要结果（[design-ch1-overview.md](design-ch1-overview.md)） | 全部 | 安南 |
| 2 总体设计 | 设计主线、架构、模块关系、一次任务的完整路径（[design-ch2-architecture.md](design-ch2-architecture.md)） | 设计创新 | 安南 |
| 3 Agent 抽象 | ACB、状态机、和内核对象的对应、监督树（[Agent 抽象与生命周期](design-ch3-agent.md)） | 设计创新、完整性 | 安南（刘金河确认） |
| 4 调度 | 两级调度、关键路径、准入、PSI、sched_ext、LLM 生成策略（[资源感知调度](design-ch4-scheduling.md)） | 设计创新、性能 | 安南（刘金河确认） |
| 5 沙箱与容错 | 分级沙箱、microVM 快照池、八类故障、检查点、故障注入（[分级沙箱与容错](design-ch5-sandbox.md)） | 完整性 | 安南 |
| 6 上下文 | 段与视图、稳定前缀、压缩、缓存亲和、和 DeepSeek 工作的关系（[design-ch6-context.md](design-ch6-context.md)） | 设计创新、性能 | 安南 |
| 7 通信 | 三种原语、句柄传递、背压（[Agent 通信](design-ch7-communication.md)） | 完整性 | 安南（刘金河确认） |
| 8 安全与观测 | 威胁模型、三层拦截、攻防演示、观测（[安全策略与可观测性](design-ch8-security.md)） | 完整性 | 安南 |
| 9 实现 | 代码规模、关键实现细节、openEuler 适配、测试与 CI、扩展点、踩过的坑（[design-ch9-implementation.md](design-ch9-implementation.md)） | 实现深度、工程质量 | 安南 |
| 10 评测 | 场景、对照组、实验矩阵；每个实验按“假设、设置、结果、分析、局限”写（[design-ch10-evaluation.md](design-ch10-evaluation.md)） | 性能、实验与分析 | 安南汇总 |
| 11 相关工作 | 和 AIOS、SchedCP、AgentCgroup、Agent libOS、Agent Substrate 等的对比（[design-ch11-related.md](design-ch11-related.md)） | 设计创新 | 安南 |
| 12 总结与展望 | 做到了什么、局限性、未来工作（多机）（[design-ch12-conclusion.md](design-ch12-conclusion.md)） | 全部 | 安南 |

## 扩展点（工程质量）

| 扩展点 | 接口 | 位置 |
|---|---|---|
| 内核调度落地 | `sched.Enforcer` | `internal/sched/enforcer.go` |
| microVM 后端 | `sandbox.VMBackend`（接口已定义；`VMPool` 已接进 tianshud，但直接调用、未经此接口） | `internal/sandbox/sandbox.go` |
| 模型后端 | `gateway.Backend` | `internal/gateway/gateway.go` |
| 上下文压缩策略 | `ctxmgr.Compressor` | `internal/ctxmgr/ctxmgr.go` |
| 能力表 | `policies/*.yaml` 与 `policy.Checker` | `internal/policy/policy.go` |

## 附录（不计入正文页数）

| 附录 | 内容 |
|---|---|
| A 合并请求清单 | 已合并的全部合并请求（[design-appA-mrs.md](design-appA-mrs.md)） |
| B 实现与验收明细 | 按模块的代码规模、发行版差异、功能冻结检查 17 项、各模块的功能验证（[design-appB-details.md](design-appB-details.md)） |

**排版**：`make paper` 按上表的顺序把各章合成一份 PDF（`docs/paper/天枢设计文档.pdf`，不进 Git），第 12 章之后按文件名接上附录 `docs/design-app*.md`。还没有文件的章放一页占位（现在 12 章都有了）；模板是 `docs/paper/main.typ`，Markdown 到 Typst 的转换在 `docs/paper/build.py`。

答辩 PPT 提纲、演示视频脚本和评委问题清单不属于设计文档正文，单独放在 [defense-plan.md](defense-plan.md)。
