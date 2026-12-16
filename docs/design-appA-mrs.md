# 附录 A 合并请求清单

所有改动都经合并请求进 main（第 9 章 9.1.4 节）。下表是截至 2026-12-16 已合并的全部合并请求，按编号排列；!11、!29 在 GitLab 上是关闭状态，不在表里（!29 的提交随 !63 一并合入）。标题照 GitLab 上的原文，「代推进」「代王浩」指由安南替队友推进、合入后请队友确认的改动。打 `v1.0` 标签前按 GitLab 的记录重新生成。

**表 A.1 合并请求**

| MR | 合并日期 | 分支 | 内容 |
|---|---|---|---|
| !1 | 11-26 | `sec-1118` | 合入角色工具策略、分级只读沙箱与 Firecracker 执行前快照 |
| !2 | 11-25 | `ljh/store` | store: SQLite WAL 持久层（acb/transitions/checkpoints 三表，modernc 纯 Go 驱动） |
| !3 | 11-25 | `ljh/acb` | acb: 新增 Cmdline 字段与 READY→FAILED 迁移边 |
| !4 | 11-25 | `ljh/cgroup` | cgroup: cgroup v2 封装 |
| !5 | 11-25 | `ljh/sched` | sched: 任务 DAG + HEFT rank(4.1) + p(t)(4.2) + 准入(4.5)，图4.2 makespan=7 验证 |
| !6 | 11-18 | `an/align-plan` | fix: 骨架对齐规划书 |
| !7 | 11-25 | `ljh/lifecycle` | lifecycle: ACB 生命周期管理 + supervisor 重启策略 + Recover（M1，itest） |
| !8 | 11-25 | `ljh/sched-psi` | sched: PSI 资源感知门控 + CgroupEnforcer（第2周，4.5/4.7） |
| !9 | 11-25 | `ljh/bus` | bus: 进程内通信总线（信箱/发布订阅/黑板CAS）+ SQLite 持久化（第7章） |
| !10 | 11-25 | `ljh/apicmd` | api/cmd: 表2.1 接口落地 + tianshud PSI 反馈接线 + 通信总线 HTTP 接口 |
| !12 | 11-29 | `RAA-1127` | 接通 Agent 工具调用、审计与实时事件，完成 11 月 29 日首版验收 |
| !13 | 11-29 | `annan` | 安南第 0 周收尾：场景一任务格式、openEuler 环境报告与兼容修复 |
| !14 | 11-29 | `an/vllm` | bench: 3090 上 vLLM 起停脚本与 /metrics 抓取 |
| !15 | 11-29 | `an/gateway` | gateway: 模型网关（限流、优先级出队、记账、全局上限）并接通 /v1/agents/{id}/llm |
| !16 | 11-29 | `an/swe-scenario` | scenarios: 场景一的四个角色和 5 个任务（依赖 !15） |
| !17 | 12-02 | `ljh/m1-task-runtime` | runtime: 按任务 argv 和工作目录启动 Agent，联动阻塞收信状态 |
| !18 | 12-03 | `wh/m1-tools` | sandbox: 补齐 M1 只读工具、角色权限和故障验证 |
| !19 | 12-03 | `ljh/w2-core` | runtime: 修复监督树恢复、PSI 权重还原及消息投递与授权 |
| !20 | 12-03 | `an/bench` | bench: 实验框架（run、collect）和八个实验的画图脚本 |
| !21 | 12-03 | `an/ctxmgr` | ctxmgr: 上下文管理器第 1 到 4 步（段存储、视图版本、稳定前缀、换出与 ctx_read） |
| !22 | 12-03 | `an/gateway-affinity` | gateway: 缓存亲和出队与 KV 准入（6.6 节） |
| !23 | 12-03 | `an/web` | web: 观测面板的四个视图，SSE 实时刷新（8.7 节） |
| !24 | 12-03 | `an/scenarios-w2` | scenarios: 场景一扩到 20 个任务；场景三的合成负载生成器 |
| !25 | 12-03 | `an/m1-integ` | scenarios: M1 联调记录、差距清单，接口出错时不让 Agent 崩溃 |
| !26 | 12-03 | `an/ctx-compress` | ctxmgr: 算法 6.1 按预算压缩视图，发 ctx.compressed（依赖 !21） |
| !27 | 12-03 | `an/design-ch6` | docs: 设计文档第 6 章（上下文）初稿 |
| !28 | 12-07 | `an/b0` | b0: LangGraph 版场景一和场景二的对照组；场景二的数据和 5 个任务 |
| !30 | 12-03 | `an/adapters` | adapters: LangGraph、AutoGen 框架适配（3.4 节） |
| !31 | 12-03 | `an/design-ch1-2` | docs: 设计文档第 1、2 章初稿（给安南改） |
| !32 | 12-03 | `an/todo-1203` | docs: 安南的待办按 12.03 的进度更新 |
| !33 | 12-03 | `an/swe-msgbytes` | scenarios: 场景一统计交接消息字节数 msg_bytes（E5，口径同 B0） |
| !34 | 12-03 | `an/design-ch10-12` | docs: 设计文档第 10、11、12 章初稿；答辩 PPT 提纲与演示视频脚本（给安南改） |
| !35 | 12-03 | `an/ruff-isort` | lint: 固定 isort 归类，修掉 bench 测试导入排序来回改 |
| !36 | 12-03 | `an/todo-merged` | docs: 待办标明 12.03 已合并的 MR |
| !37 | 12-03 | `an/verify-main` | verify: 合并后在虚拟机上复验 main；补上预跑分支的提交，修场景三故障注入，加适配器工具验收 |
| !38 | 12-03 | `an/verify-more` | verify: 补测 oom、hang、工具循环和 3090 真模型；修网关对 Qwen3 回复的解析 |
| !39 | 12-03 | `ljh/m1-workspace-tools-latest` | runtime: 接入 M1 工作区工具并通过五任务真机验收 |
| !40 | 12-03 | `an/issues-1203` | docs: 待办和 12.03 记录补上 issue #1–#9 编号；M1 按 !39 打勾 |
| !41 | 12-03 | `ljh/runtime-faults` | runtime: 修复旧 cgroup 复用、内存配额、OOM 归因与超时回收 |
| !42 | 12-03 | `ljh/issue5-recovery` | runtime: 修复重启后任务丢失和接管 Agent 退出状态滞留 |
| !43 | 12-03 | `ljh/issue10` | test(policy): 显式设置 M1 测试工作区根目录的权限 |
| !44 | 12-03 | `ljh/issue10` | test(policy): 按环境开关运行 M1 真实 bwrap 用例 |
| !45 | 12-03 | `an/test-platform` | docs: 测试以 openEuler 为准，多系统兼容作为附加项（AGENTS.md、docs/compat.md） |
| !46 | 12-07 | `an/wh-chaos` | tsctl chaos：六种故障注入（王浩 第 5 章，安南代推进） |
| !47 | 12-07 | `an/wh-runtime-inputs` | sandbox: 运行时派生的 Agent 从任务工作目录读只读输入（#8，代王浩） |
| !48 | 12-07 | `an/wh-audit` | policy/obs: 启动时严格校验能力表；审计日志哈希链与 tsctl audit verify（代王浩推进，请王浩审） |
| !49 | 12-07 | `an/wh-attacks` | 两个攻防演示：提示词注入窃取密钥、越权读别的 Agent（王浩 第 8 章，安南代推进） |
| !50 | 12-07 | `an/wh-analyst-bash` | sandbox: 场景二 Analyst 的 bash 在只读数据目录里真正执行（#7 第一块，代王浩） |
| !51 | 12-07 | `an/wh-tool-exit` | 工具非零退出也存段，回复带 exit_code（王浩，安南代推进） |
| !52 | 12-07 | `an/wh-bash-l1` | sandbox: 通用 bash 的 L1 受限执行与目录检查点回滚（王浩 #7 第 2 块，安南代推进） |
| !53 | 12-07 | `an/wh-ebpf` | eBPF LSM 第三层拦截与观测探针，不引入新依赖（王浩 第 8 章，安南代推进） |
| !54 | 12-07 | `an/wh-l3pool` | L3：快照池、tsagent exec/put/get、make rootfs（王浩 第 5 章，安南代推进） |
| !55 | 12-07 | `an/wh-e4` | 王浩 E4 容错实验（故障注入 0–20%，openEuler 结果），安南代推进 |
| !56 | 12-07 | `an/wh-e6` | 王浩 E6 安全实验（12 种攻击，天枢 12/12、误拦 0/6），安南代推进 |
| !57 | 12-07 | `an/wh-e3` | 王浩 E3 沙箱开销实验（L0/L1/L3 启动延迟和内存，openEuler 结果），安南代推进 |
| !58 | 12-07 | `an/wh-taint` | policy: 污点审批简化版——视图有不可信段时拒绝 approve_if_tainted 的工具（默认关，王浩 8.4 节，安南代推进） |
| !59 | 12-07 | `an/gw-retry` | gateway：退避重试、按后端熔断、转备用后端（5.4 节） |
| !60 | 12-04 | `ljh/w3-sched-experiments` | sched: 接入 sched_ext 与 E1/E8 实验，记录接口冻结基线 |
| !61 | 12-04 | `ljh/w3-llm-sched` | sched: 增加 LLM 策略生成与真机切换验收 |
| !62 | 12-07 | `ljh/w4-design-evaluation` | docs: 第四周 A 线设计与 E1/E8 评测 |
| !63 | 12-07 | `an/integ-1205` | 集成 12.07：合入开着的 17 个 MR（!28 !29 !46–!59 !62），openEuler 整体验收 16 项通过 |
| !64 | 12-07 | `an/integ-1205` | docs: 待办更新到 12.07（!63 之后补上） |
| !65 | 12-10 | `ljh/a-line-closeout` | runtime: 补齐 A 线调度、通信验收与 E1 分阶段计时 |
| !66 | 12-10 | `an/l1-never` | sandbox: L1 按 fs.never 盖住任意深度的名字和工作目录里的绝对路径 |
| !67 | 12-10 | `an/no-think` | gateway、B0：实验统一关掉 Qwen3 思考模式（#9），修好场景二在真模型下跑不通的三处 |
| !68 | 12-10 | `an/freeze-check` | scripts: M3 功能冻结检查脚本和 12.13 检查记录底稿 |
| !69 | 12-10 | `an/todo-1210` | docs: 待办更新到 12.10 |
| !70 | 12-10 | `an/memfix` | sched: 角色内存估计只用于准入，不再写成 Agent 的 memory.max |
| !71 | 12-10 | `an/swe-all` | 冻结检查全量跑出的三处问题，补场景一 20 任务和连续 20 个 L3 沙箱的记录 |
| !72 | 12-10 | `an/todo-1210b` | docs: 待办更新（!65、!70、!71） |
| !73 | 12-10 | `an/e2-subq` | scenarios/data：题面附上预设子问题，两边共用 question_text（E2 成功率口径） |
| !74 | 12-10 | `an/freeze-gaps` | 冻结检查补路线三对照，E5/E7 预跑，arm.py 以 m1.yaml 为底，设计文档第 6、10 章更新 |
| !75 | 12-10 | `an/panel-figs` | lifecycle、api：记工具调用次数；冻结检查补面板截图 |
| !76 | 12-10 | `ljh/closeout-lifecycle` | lifecycle: 修冻结 Agent 不被监督、Spawn 先启动后登记、socket 靠环境继承 |
| !77 | 12-10 | `an/doc-aline` | 设计文档第 3、4、7 章初稿（A 线代写，待刘金河审改） |
| !78 | 12-10 | `an/doc-bline` | 设计文档第 5、8 章初稿（B 线代写，待王浩审改） |
| !79 | 12-10 | `an/doc-ch10` | docs: 第 10 章补 E3、E4、E6，表号重排 |
| !80 | 12-10 | `an/doc-impl` | 设计文档第 9 章实现初稿；make paper 把 12 章排成 PDF |
| !81 | 12-10 | `an/slides` | slides：答辩 PPT 初稿（16 页 + 2 页备用） |
| !82 | 12-10 | `an/doc-figs` | 设计文档 PDF：Mermaid 图导出成图片、第 8 章面板局部图、封面提交号开关 |
| !83 | 12-10 | `an/doc-panel2` | 面板图重截替换、删待补；PDF 图改浮动；PPT 面板图更新 |
| !84 | 12-10 | `an/fix-12` | gateway、B0：工具说明加一句按步骤调完就收尾（#12） |
| !85 | 12-10 | `ljh/closeout-fixes-1210` | bench、scripts：验收脚本清干净再跑；冻结检查把产物属主交还调用者 |
| !86 | 12-11 | `an/m3-prep` | docs: 接口冻结签核单；api.md 补记两处扩展；待办更新 |
| !87 | 12-11 | `ljh/psi-boot-note` | docs: 记录 psi=1 的持久化做法；接口冻结基线签核（刘金河） |
| !88 | 12-11 | `ljh/psi-boot-note` | docs: 记录 M0 第三方独立加载 scx_simple 的验收结果 |
| !89 | 12-11 | `ljh/m2-combination` | lifecycle: 重启时重建 Agent cgroup，绕开内核 kill_seq 比对缺陷 |
| !90 | 12-11 | `ljh/sandbox-entry` | runtime: 沙箱级别只到 L1，microVM 隔离走能力表；补内核缺陷与局限说明 |
| !91 | 12-11 | `ljh/freeze-doc-sync` | docs: 冻结检查记录同步 12.12 的结论 |
| !92 | 12-11 | `ljh/chaos-oom-fix` | tsctl: chaos oom 按匿名页收紧上限并轮询 OOM 计数 |
| !93 | 12-15 | `an/m3-prep` | 场景二、B0 工具语义对齐（查 E2 token 差）；arm.py 接真模型、E2 正式配置、E7 场景级实验 |
| !94 | 12-16 | `an/b0-review` | B0：超时不再崩掉；12.16 补审 B0 |
| !95 | 12-16 | `an/bline-takeover` | B 线接管（一）：接口签核、第 5/8 章待确认项定稿、audit: deny_only 生效 |
