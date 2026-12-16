# 第 11 章 相关工作

> 执笔：安南。对应评分：设计创新。
> 每篇工作的描述都按原文核对过（2026-12-16，依据各篇 arXiv 摘要和正文、Agent Substrate 的官方文档），引用的数字注明了版本。答辩时「你们和 AIOS 有什么区别」几乎必问，11.5 节的表就是回答的底稿。

## 11.1 把 Agent 当成系统资源来管理

**AIOS**[2] 提出一个「LLM Agent 操作系统」：把 LLM 和工具当作要统一管理的资源，由 AIOS 内核提供调度、上下文管理、内存管理、存储管理和访问控制，Agent 经 SDK 调用这些服务；论文报告在多种框架写的 Agent 上执行速度最高提升 2.1 倍。我们借鉴了「LLM 即资源」的抽象：天枢的模型网关同样把模型调用当成要排队、限流、记账的资源（第 6 章 6.6 节、`internal/gateway`）。不同在于落点：AIOS 的「内核」是运行在宿主操作系统之上的 Python 服务，调度在应用层排队，宿主内核看不到 Agent；天枢把 Agent 落成内核看得见的对象，每个 Agent 一个 cgroup、工具调用一个子 cgroup，资源限制和隔离由内核执行（第 3、4、5 章）。

**Agent libOS**[6] 是一个借鉴 library OS 的 Agent 运行时：每个长期运行的 Agent 是一个 AgentProcess，有进程身份、进程内的对象内存、消息队列、工具表、预算、检查点和显式的能力（capability）；它的核心约束是「模型能看到的动作可以随自我演化而变，但资源权限只能经显式、可审计的运行时原语改变」，并在操作准入之外再做信息流准入。这是和天枢思路最接近的工作，可以作为「把 Agent 当进程来管」这条主线方向正确的佐证。它在摘要里明确写了不提供内核级沙箱、不防提示注入、不能回滚不可逆的外部副作用；天枢在这一点上更进一步：L1 用 bubblewrap 加临时 cgroup，L3 用 Firecracker microVM，并在危险操作前快照、出错回滚（第 5 章）。反过来，它的信息流标签比天枢的污点标记（第 8 章）细，是我们可以借鉴的方向。

**Agent Substrate**[1] 是 Google 开源的 Kubernetes 上的 Agent 执行底座，面向大部分时间在等输入的交互式 Agent：应用决定何时挂起，挂起时把 Agent 的内存和本地文件快照存到对象存储，有请求时恢复到预热好的 Worker 池里任一台有空余的 Worker 上，官方文档称不到一秒；沙箱用 gVisor 或 Cloud Hypervisor（microVM）。我们借鉴「快照挂起、预热池恢复」的做法，在单机上用 Firecracker 快照池实现同样的事（第 5 章）；多机是天枢的未来工作（第 12 章）。

## 11.2 操作系统层的调度与资源控制

**SchedCP**[3] 是一个以 MCP 服务器形式提供的控制面，含负载分析、调度策略库和执行验证器，在它上面由多 Agent 系统 sched-agent 分析负载、生成 eBPF 调度策略，验证后经 sched_ext 加载进内核；论文报告相对朴素的 Agent 做法性能最高提升 1.79 倍、成本降低 13 倍。我们借鉴「策略由 LLM 生成、验证器把关」的流程，作为加分项（第 4 章 4.9 节）。区别有两点：SchedCP 让 LLM 为通用负载写调度器代码，天枢的 sched_ext 策略是固定的三级队列，服务多 Agent 任务的关键路径，由运行时把每个 Agent cgroup 的类别写进 BPF map；LLM 只在固定模板里调三个整数参数，配合性能门槛和自动回退，不生成代码。

**AgentCgroup**[4] 先测量后设计。测量部分在 SWE-rebench 的 144 个软件工程任务、两个模型上分析沙箱里的编程 Agent，结论是：OS 层的执行（工具调用、容器和 Agent 初始化）占端到端延迟的 55% 到 60%（现行 v3 摘要；v1、v2 写的是 56% 到 74%）；并发的瓶颈是内存而不是 CPU；内存尖峰由工具调用引起，峰均比最高 15.4 倍；资源需求在任务、运行和模型之间都很难预测。设计部分是按工具调用边界划分的 cgroup 层级，加上 sched_ext 和 memcg_bpf_ops 在内核里执行、按运行时监测自适应调整的 eBPF 控制器。我们直接采用「工具调用一个子 cgroup」的粒度，也以它「内存是瓶颈」的测量结论作为天枢把内存放在准入第一位的动机（第 4 章；第 10 章 E1 的结果也是如此）。在此之上，天枢加上任务 DAG（关键路径优先级）和上下文两个维度；后者的 KV 准入目前在模型网关里按在途请求的 token 数做（第 6 章 6.6 节），调度器五维资源向量里的 `kv` 一维保留在接口里，还没有调用方声明需求。

## 11.3 可观测性

**AgentSight**[5] 指出 Agent 的高层意图（发给 LLM 的提示）和底层动作（系统调用）之间有「语义鸿沟」，提出「边界追踪」：不改 Agent 代码，用 eBPF 在稳定的系统接口上截获 TLS 加密的 LLM 流量来提取意图，同时监视内核事件，再把两路跨进程关联起来；开销不到 3%，能发现提示注入、空耗资源的推理循环和多 Agent 之间的协调瓶颈。我们借鉴它在系统层用 eBPF 观测的方法。不同在于天枢本身就是 Agent 的运行时，模型调用和工具调用都经过 tianshud，意图一侧不用从加密流量里还原：观测事件直接带着 ACB 和任务 DAG 的身份，面板按 Agent 和任务把模型调用、工具调用、策略拦截放在同一条时间线上（第 8 章、`web/`）；代价是只能看到接入天枢的 Agent。

## 11.4 上下文与推理引擎

**MemGPT**[7] 把上下文当成分层内存，由模型自己决定换入换出。天枢借鉴了分层，但换入换出由 Runtime 统一管理（第 6 章 6.5 节，工具结果超过 2000 token 只留存根，Agent 需要时调 `ctx_read`），并且段可以跨 Agent 共享、按视图授权，这是单 Agent 的 MemGPT 没有的。

**vLLM**[8]、**SGLang**[9] 在推理引擎里做分页 KV cache 和前缀缓存。天枢在它们上面一层：不改引擎，而是通过调整 prompt 布局（稳定前缀）和请求顺序（缓存亲和出队）让引擎已有的前缀缓存更容易命中（第 6 章 6.4、6.6 节）。我们的实验后端就是 vLLM 0.8.5，打开了前缀缓存（`docs/env.md`）。

**DeepSeek 的几份技术报告**给了上下文管理的直接参考。V3.2[10] 在搜索 Agent 上比较了上下文超过窗口 80% 时的三种处理（摘要后重来、丢掉最早 75% 的工具调用历史、清空全部工具调用历史），并规定只有新的用户消息到来时才清掉历史上的思考内容、工具调用和结果照留；V4[11] 用交替的压缩注意力（CSA、HCA）把百万 token 时 V4-Pro 的 KV cache 降到 V3.2 的约 10%，并且在有工具调用的对话里跨用户消息保留思考；V4.1-Flash[12] 进一步把 KV cache 压到每 token 890 字节，并把存在 SSD 或主机内存上的持久化 KV cache 缩到 V4-Flash 的约 1/8。天枢的压缩算法 6.1（换出、丢弃、摘要、重置）参考了 V3.2 的这几种做法，具体对应在第 6 章 6.2 节；区别是天枢换出的内容能用 `ctx_read` 读回、压缩生成新的视图版本可以回滚。

## 11.5 对照总表

**表 11.1 相关工作对照**

| 工作 | 做了什么 | 天枢借鉴什么 | 天枢的不同 |
|---|---|---|---|
| AIOS | LLM、工具当资源，「AIOS 内核」统一调度、管上下文和存储 | 「LLM 即资源」 | 落到宿主内核机制（cgroup、eBPF、KVM），不止应用层排队 |
| SchedCP | LLM Agent 生成 eBPF 调度策略，验证后经 sched_ext 加载 | 生成加验证的流程 | 策略面向多 Agent 任务的关键路径 |
| AgentCgroup | 测量 Agent 的 OS 资源行为；工具调用粒度的 cgroup，sched_ext 加 memcg 的 eBPF 控制 | 子 cgroup 粒度，「内存是瓶颈」的结论 | 加上任务 DAG 和上下文两维 |
| AgentSight | eBPF 边界追踪，关联 LLM 流量和内核事件 | 系统层观测方法 | 运行时自己知道意图，事件直接带 ACB 和 DAG 身份 |
| Agent libOS | AgentProcess：身份、能力、预算、检查点、审计、信息流准入 | 方向一致 | 补上内核级沙箱（bubblewrap、microVM）和快照回滚 |
| Agent Substrate | K8s 上挂起到存储、预热池上亚秒恢复，gVisor 或 microVM 隔离 | 快照挂起、预热池 | 单机上用 Firecracker 快照池 |
| MemGPT | 分层上下文，模型自己换入换出 | 分层 | Runtime 统一管理，跨 Agent 共享 |
| vLLM、SGLang | 分页 KV cache、前缀缓存 | 作为后端 | 在上一层调布局和请求顺序 |
| DeepSeek V3.2、V4、V4.1-Flash | Agent 上下文管理、思考保留规则、KV 压缩、持久化 KV cache | 压缩策略 | 换出可读回、压缩可回滚 |

一句话概括天枢的位置：**相关工作大多只做调度、观测、沙箱或上下文中的一项，或者只在应用层做；天枢把这几项放在同一个「Agent 即进程」的抽象下，并且落到内核机制上。**

## 参考文献

[1] GOOGLE. Agent Substrate[EB/OL]. 2026. https://github.com/agent-substrate/substrate ；GKE 文档：https://docs.cloud.google.com/kubernetes-engine/ai-ml/about-agent-substrate

[2] MEI K, ZHU X, XU W, 等. AIOS: LLM Agent Operating System[C]//Conference on Language Modeling (COLM). 2025. arXiv:2403.16971.

[3] ZHENG Y, HU Y, ZHANG W, 等. Towards Agentic OS: An LLM Agent Framework for Linux Schedulers[C]//ML for Systems Workshop at NeurIPS. 2025. arXiv:2509.01245.

[4] ZHENG Y, FAN J, FU Q, 等. AgentCgroup: Understanding and Controlling OS Resources of AI Agents[Z]. 2026. arXiv:2602.09345v3.

[5] ZHENG Y, HU Y, YU T, 等. AgentSight: System-Level Observability for AI Agents Using eBPF[C]//PACMI. 2025. arXiv:2508.02736.

[6] ZHANG Y. Agent libOS: A Runtime Substrate for Capability-Controlled Self-Evolving LLM Agents[Z]. 2026. arXiv:2606.03895v3.

[7] PACKER C, WOODERS S, LIN K, 等. MemGPT: Towards LLMs as Operating Systems[Z]. 2023. arXiv:2310.08560.

[8] KWON W, LI Z, ZHUANG S, 等. Efficient Memory Management for Large Language Model Serving with PagedAttention[C]//Proceedings of the 29th Symposium on Operating Systems Principles (SOSP). 2023. arXiv:2309.06180.

[9] ZHENG L, YIN L, XIE Z, 等. SGLang: Efficient Execution of Structured Language Model Programs[C]//Advances in Neural Information Processing Systems (NeurIPS). 2024. arXiv:2312.07104.

[10] DEEPSEEK-AI. DeepSeek-V3.2: Pushing the Frontier of Open Large Language Models[Z]. 2025. arXiv:2512.02556.

[11] DEEPSEEK-AI. DeepSeek-V4: Towards Highly Efficient Million-Token Context Intelligence[Z]. 2026. arXiv:2606.19348；解读见 BURTENSHAW B. DeepSeek-V4: a million-token context that agents can actually use[EB/OL]. Hugging Face, 2026. https://huggingface.co/blog/deepseekv4

[12] DEEPSEEK-AI. DeepSeek-V4.1-Flash: Pushing the Limits of KV Cache Compression[Z]. 2026. arXiv:2609.19969.
