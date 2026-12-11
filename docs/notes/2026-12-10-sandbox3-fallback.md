# 第 5 章 `tsctl spawn --sandbox 3`：确认走退路（2026-12-10）

负责人确认：**不补实现，按规划书写好的退路处理**，文档里把口径写清楚。下面是可直接替换 `docs/design-ch5-sandbox.md` 第 5.3.5 节那条"待负责人确认"的文字（安南统稿时用）。

## 替换文字（5.3.5 局限与退路）

> **`tsctl spawn --sandbox 3` 未做，按退路验收。** 规划书第 5 章验收第 4 条希望"Agent 进程本身跑在 microVM 里"；天枢的做法是按能力表把**工具调用**送进 microVM——Agent 进程在宿主上，它发起的 L3 工具在它独占的 VM 里执行（5.3.2 节），API 的 `sandbox_level` 只记录在 ACB，不改变工具走哪一级。这样做的理由有两个：一是隔离的粒度应当跟着不可信输入走，不可信的是模型生成的命令和代码，而不是 Agent 进程本身；二是 Agent 进程需要和 `tianshud` 走 Unix socket、共享段和信箱，搬进 microVM 会把通信路径整体重做，收益只在"整个 Agent 被攻破"这一种场景，和风险不成比例。
>
> 验收改用两条脚本：`scripts/l3-accept.py`（经能力表让 coder 的 `bash` 在 microVM 里跑 pytest）和 `TestVMPoolL3`（快照池、`rm -rf /` 回滚、冷启动对照）。它们覆盖了第 4 条的实质要求：不可信代码在独立内核里执行、快照恢复显著快于冷启动、破坏后能回滚。`tsctl spawn` 后来补上了 `--sandbox 0..3`（12.11），`2/3` 在 `lifecycle.Spawn` 显式拒绝并提示按能力表走 L3，入口不再“假装”支持把 Agent 搬进 VM。

## 答辩口径（被问到就这样答）

- "Agent 进程在不在 microVM 里？"——**不在，工具在。** 这是第 5 章的设计决定：隔离跟着不可信输入走，Agent 进程留在宿主是为了保留 socket、共享段和信箱这些机制；对应地，microVM 的入口是能力表里的工具级别，不是 `tsctl spawn` 的一个开关。
- "那第 5 章验收第 4 条算不算过了？"——**按退路过。** 实质能力（microVM 里跑 pytest、快照恢复 25.5 ms vs 冷启动 871 ms、`rm -rf /` 回滚）都在 `scripts/l3-accept.py` 和 `TestVMPoolL3` 里有真机记录；差的是"Agent 进程本身"这个形式。
- "为什么不补？"——补的话要重做 Agent 与 `tianshud` 的通信路径（socket、共享段、信箱），而它防的是"Agent 进程整体被攻破"，能力表和 L1/L3 工具沙箱已经覆盖了主要的攻击面；冻结前的时间投在 E2/E5 的正式实验上收益更高。

## 相关位置（统稿时一并改）

- `docs/design-ch5-sandbox.md:180`（局限里的"待负责人确认"）
- `docs/design-ch5-sandbox.md:304`（局限汇总里的同一句）
- `docs/notes/2026-12-13-功能冻结检查.md` 第 5 章表里 `tsctl spawn --sandbox 3` 那一行的"12.13 结果"列，填"按退路，见 5.3.5；`l3-accept.py` + `TestVMPoolL3` 已验"
