# 第 11 章 相关工作

> 初稿，执笔：安南。对应评分：设计创新。
> 本章的对照底稿是规划书 1.7 节表 1.4。**对每篇工作的描述目前只依据规划书里的概括，定稿前要逐篇对照原文核对**（标「【待核对原文】」），尤其是引用的数字和对方自述的局限。答辩时「你们和 AIOS 有什么区别」几乎必问，11.4 节的表就是回答的底稿。

## 11.1 把 Agent 当成系统资源来管理

**AIOS**[2] 把 LLM 调用、存储、工具当作「系统资源」，在 Python 层统一调度。我们借鉴了「LLM 即资源」的抽象：天枢的模型网关同样把模型调用当成要排队、限流、记账的资源（第 6 章 6.6 节、`internal/gateway`）。不同在于落点：AIOS 的调度在应用层排队，天枢把 Agent 落成内核看得见的对象，每个 Agent 一个 cgroup、工具调用一个子 cgroup，资源限制和隔离由内核执行（第 3、4、5 章）。【待核对原文】

**Agent libOS**[6] 把长期运行的 Agent 当进程，提供身份、生命周期、能力、检查点和审计。这是和天枢思路最接近的工作，可以作为「把 Agent 当进程来管」这条主线方向正确的佐证。它自述不提供内核级沙箱，天枢用 L3 microVM 补上了这一块（第 5 章）。【待核对原文】

**Agent Substrate**[1] 是 Kubernetes 上的 Agent 执行底座，空闲 Agent 挂起到存储、亚秒级恢复。我们借鉴「挂起与恢复」和沙箱池的做法，在单机上用 microVM 快照实现同样的事；多机是天枢的未来工作（第 12 章）。【待核对原文】

## 11.2 操作系统层的调度与资源控制

**SchedCP**[3] 让 LLM Agent 生成 eBPF 调度策略，经 sched_ext 加载进内核。我们借鉴「策略由 LLM 生成、验证器把关」的流程，作为加分项（第 4 章 4.9 节）；区别是天枢的策略是 Agent 感知的，服务于多 Agent 任务的关键路径，而不是通用负载。【待核对原文】

**AgentCgroup**[4] 按工具调用的边界划 cgroup，用 sched_ext 和 memcg 控制资源，并测得 OS 层执行占端到端延迟的 56% 到 74%、内存是主要瓶颈。我们直接采用「工具调用一个子 cgroup」的粒度，也以它的测量结论作为天枢在 OS 层做调度和准入的动机；在此之上，天枢再加上任务 DAG 和上下文两个维度（第 4 章五维资源向量里的 `kv` 一维，打算和网关的 KV 准入对接，接口待刘金河确认）。【待核对原文：56–74% 的口径】

## 11.3 可观测性

**AgentSight**[5] 用 eBPF 从系统层观测 Agent 的行为。我们借鉴它的观测方法；不同在于天枢把观测事件和 ACB、任务 DAG 关联起来：观测面板按 Agent 和任务把模型调用、工具调用、策略拦截放在同一条时间线上（第 8 章 8.7 节，`web/`）。【待核对原文】

## 11.4 上下文与推理引擎

**MemGPT**[7] 把上下文当成分层内存，由模型自己决定换入换出。天枢借鉴了分层，但换入换出由 Runtime 统一管理（第 6 章 6.5 节，工具结果超过 2000 token 只留存根，Agent 需要时调 `ctx_read`），并且段可以跨 Agent 共享、按视图授权，这是单 Agent 的 MemGPT 没有的。

**vLLM**[8]、**SGLang**[9] 在推理引擎里做分页 KV cache 和前缀缓存。天枢在它们上面一层：不改引擎，而是通过调整 prompt 布局（稳定前缀）和请求顺序（缓存亲和出队）让引擎已有的前缀缓存更容易命中（第 6 章 6.4、6.6 节）。我们的实验后端就是 vLLM 0.8.5，打开了前缀缓存（`docs/env.md`）。

**DeepSeek V3.2、V4、V4.1**[10–12] 的报告讨论了 Agent 任务的上下文管理策略、工具调用之间保留思考、KV cache 压缩和持久化的前缀缓存。天枢的压缩算法 6.1（换出、丢弃、摘要、重置）和第 6 章的整体设计参考了这三篇，具体对应关系在第 6 章 6.2 节展开。

## 11.5 对照总表

**表 11.1 相关工作对照**（由规划书表 1.4 整理）

| 工作 | 做了什么 | 天枢借鉴什么 | 天枢的不同 |
|---|---|---|---|
| AIOS | LLM、存储、工具当系统资源，Python 层调度 | 「LLM 即资源」 | 落到内核机制（cgroup、eBPF、KVM），不止应用层排队 |
| SchedCP | LLM 生成 eBPF 调度策略，sched_ext 加载 | 生成加验证的流程 | 策略 Agent 感知，服务多 Agent 任务 |
| AgentCgroup | 工具调用粒度的 cgroup，sched_ext 加 memcg | 子 cgroup 粒度和测量结论 | 加上任务 DAG 和上下文两维 |
| AgentSight | eBPF 系统级观测 Agent | 观测方法 | 事件和 ACB、任务 DAG 关联 |
| Agent libOS | Agent 当进程：身份、生命周期、能力、检查点、审计 | 方向一致 | 补上内核级沙箱（microVM） |
| Agent Substrate | K8s 上的执行底座，挂起到存储、亚秒级恢复 | 挂起恢复、沙箱池 | 单机上用 microVM 快照 |
| MemGPT | 分层上下文，模型自己换入换出 | 分层 | Runtime 统一管理，跨 Agent 共享 |
| vLLM、SGLang | 分页 KV cache、前缀缓存 | 作为后端 | 在上一层调布局和请求顺序 |
| DeepSeek V3.2、V4、V4.1 | Agent 上下文管理、KV 压缩、持久化前缀缓存 | 压缩策略 | 第 6 章展开 |

一句话概括天枢的位置：**相关工作大多只做调度、观测、沙箱或上下文中的一项，或者只在应用层做；天枢把这几项放在同一个「Agent 即进程」的抽象下，并且落到内核机制上。**

## 参考文献

编号和条目照抄规划书的参考文献表（已是 GB/T 7714 格式），定稿时补上网址或 arXiv 号【待补】。

[1] GOOGLE. Agent Substrate[Z]. 2026.
[2] MEI K, ZHU X, XU W, 等. AIOS: LLM Agent Operating System[Z]. 2024.
[3] ZHENG Y, HU Y, ZHANG W, 等. Towards Agentic OS: An LLM Agent Framework for Linux Schedulers[Z]. 2025.
[4] ZHENG Y, 等. AgentCgroup: Understanding and Controlling OS Resources of AI Agents[Z]. 2026.
[5] ZHENG Y, 等. AgentSight: System-Level Observability for AI Agents Using eBPF[Z]. 2025.
[6] ZHANG Y. Agent libOS: A Runtime Substrate for Capability-Controlled Self-Evolving LLM Agents[Z]. 2026.
[7] PACKER C, WOODERS S, LIN K, 等. MemGPT: Towards LLMs as Operating Systems[Z]. 2023.
[8] KWON W, LI Z, ZHUANG S, 等. Efficient Memory Management for Large Language Model Serving with PagedAttention[C]//Proceedings of the 29th Symposium on Operating Systems Principles (SOSP). 2023.
[9] ZHENG L, YIN L, XIE Z, 等. SGLang: Efficient Execution of Structured Language Model Programs[C]//Advances in Neural Information Processing Systems (NeurIPS). 2024.
[10] DEEPSEEK-AI. DeepSeek-V3.2: Pushing the Frontier of Open Large Language Models[Z]. 2025.
[11] HUGGING FACE. DeepSeek-V4: a million-token context that agents can actually use[Z]. 2026.
[12] DEEPSEEK-AI. DeepSeek-V4.1-Flash: Pushing the Limits of KV Cache Compression[Z]. 2026.
