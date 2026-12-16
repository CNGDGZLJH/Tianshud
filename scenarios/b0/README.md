# B0 对照组：LangGraph 版的场景一和场景二

规划书 9.2 节：**同样的 Agent 逻辑直接用 LangGraph 写：模型直连 API，工具用 subprocess 在宿主机上跑，没有任何天枢的机制。**
实验 E2（上下文）、E4（容错）、E5（通信）、E6（安全）都拿它当基线。

负责人：安南。**按 9.2 节的要求，这份代码要请一位不负责它的队友审一遍，确认没有故意写差。**

## 怎么跑

```bash
# 场景一（修 bug），模拟服务加载 tools/scripts/swe_*.json
python3 tools/mock_llm.py --no-delay --script tools/scripts/swe_planner.json --script tools/scripts/swe_coder.json \
    --script tools/scripts/swe_tester.json --script tools/scripts/swe_reviewer.json &
python3 scenarios/b0/swe.py --task humanize-001 --backend mock --header -v

# 场景二（并行数据分析），模拟服务加载 tools/scripts/data_*.json
python3 tools/mock_llm.py --no-delay --script tools/scripts/data_coordinator.json \
    --script tools/scripts/data_analyst.json --script tools/scripts/data_reporter.json &
python3 scenarios/b0/data.py --task data-001 --backend mock --header -v

# 真模型：--backend vllm（先开 3090 的 vLLM 和端口转发，见 docs/env.md）或 --backend deepseek（要 DEEPSEEK_API_KEY）
```

每次运行输出一行 CSV，列和天枢版的 `scenarios/swe/run.py` 一样（`bench/collect.py` 的 COLUMNS，`config` 列是 `B0`），
末尾多三列：`task`、`n_agents`、`msg_bytes`。`msg_bytes` 是 Agent 之间传递的字节数（消息正文加附带内容），给实验 E5 用。
`--keep` 保留工作目录（场景二还会把报告存成 `report.md`）。依赖 `langgraph==1.2.25`（`requirements-dev.txt`，`make setup` 会装）。

## 怎样保证公平（9.2 节）

| 要求 | 怎么做到的 |
|---|---|
| 同样的模型 | 后端从同一份 `configs/dev.yaml` 读（地址、模型名、密钥环境变量都一样）；请求体同样是 `model`、`messages`、`temperature=0`、`tools` |
| 同样的提示词 | 场景一的角色说明、工具表、`MAX_STEPS`、`MAX_ROUNDS` 直接 import `scenarios/swe/agents/common.py`；场景二两边都 import `scenarios/data/roles.py`；工具提示词和网关的 `ToolPrompt` 一字不差（测试从 `internal/gateway/reply.go` 里取字面量比对） |
| 同样的工具 | `read_file`、`list_dir`、`grep`、`bash` 的参数、输出和失败语义与天枢一致（命令非零退出时输出和「[退出码 N]」照样交回，执行器本身出错 500、超时 504、参数不对 400、不在能力表 403），超时同为 120 秒 |
| 同样的流程 | 场景一逐个节点对应 `planner.py`、`coder.py`、`tester.py`、`reviewer.py`：同样的交接内容、同样的打回上限；模拟服务下各角色的模型调用次数和天枢版完全相同（测试里比对） |
| 同样的并发上限 | 每个后端的并发上限取配置里的 `max_inflight`（网关按后端限流）；场景二的 Analyst 并行数 `--max-concurrency` 默认 5 |
| 不故意写差 | 场景二把数据说明放在具体问题之前，前缀相同的部分后端自己的前缀缓存照样能命中；工具结果、对话历史都完整保留，不做任何截断 |

B0 **没有**的正是要量的天枢机制：没有共享段（别人发来的内容整段复制进自己的历史）、没有稳定前缀排序、
没有工具结果换出和压缩、没有优先级出队和缓存亲和、没有沙箱和审计、没有监督树重启、没有全局 token 上限。

## 和天枢版的对应关系

**场景一**（`swe.py`）：`START → planner → coder → tester → reviewer`，Reviewer 打回时回到 `coder`，通过或放弃时结束。

| 天枢版 | B0 |
|---|---|
| 每个角色一个进程，tianshud 管生命周期 | 每个角色一个 LangGraph 节点，同一进程 |
| 信箱 `send/recv`，消息只带段句柄（refs） | 图的状态里传一条消息，附带内容的完整副本 |
| 黑板放队伍名单 | 不需要（节点之间按图的边交接） |
| `me.llm()` 陷入 tianshud，经网关 | 直连后端（`llm.py`） |
| `me.tool()` 在沙箱里执行 | 在宿主机工作目录里 subprocess 执行（`hosttools.py`） |
| Planner 收到「通过」后发「收工」，等子 Agent 退出 | 图结束 |

**场景二**（`data.py`）：`START → coordinator →（Send × N）→ analyst → reporter → END`，是 LangGraph 的 map-reduce 写法。
任务格式、数据、判分见 `scenarios/data/README.md`。

## 口径说明（12.10 刘金河审查，12.11 落实；12.16 安南补审）

审查记录见 `docs/notes/2026-12-10-b0-review.md`（基线 df854c4），之后的改动由安南在 12.16 接管后补审，见 `docs/notes/2026-12-16-B0补审.md`；两次的结论都是同意把 B0 作为 E2、E4、E5、E6 的基线。报告里引用 B0 的数字时注意：

- **`p95_latency_ms` 两边不可比。** B0 填的是客户端 HTTP 往返，天枢版这一列一直为空。E7 用 `bench/e7_noop.py` 和 eBPF 探针单独量，不读这一列；报告里不要拿它做天枢和 B0 的对比。
- **超时语义不同。** B0 的超时只在发模型请求前检查，单个工具最长 120 秒，累计可以超过 `task["timeout_s"]`；天枢是任务超时后守护进程杀掉整个 Agent 树、任务记 FAILED。E2、E5 不受影响；E4 若补 B0 档，成功率对比要写明「B0 的超时是模型侧截断，天枢是进程被杀」。
- **`oom`、`restarts` 恒为 0，`cost_cny` 为空。** 符合「没有天枢机制」的定义，不拿这几列做 E4 对比。
- **场景一的成功率可能受沙箱策略影响。** 天枢的 `bash` 走 L1 白名单（`configs/m1-policies`），B0 直接在宿主 shell 跑。天枢拒了某条命令导致失败，是能力表加沙箱的效果，不是上下文机制的效果，E2 报告里要分开说。
- **工具失败的返回两边一字不差**（12.11）：命令非零退出、`read_file` 读不存在的文件，都交回报错原文加 `[退出码 N]`；上一次失败的调用原样再发时不执行、提示换写法（`agent.REPEAT_HINT`）。见 `docs/notes/2026-12-11-E2-token差.md`。
- **vLLM 0.8.5 的 V1 引擎不在 usage 里填缓存命中。** 用 V1 起的 vLLM 上 `tokens_cached` 是 0；正式 E2 用 V0 引擎起（`VLLM_USE_V1=0`），见 `bench/experiments/E2.yaml`。
- **等模型回复时到点或连不上，记一行 success=0，不崩**（12.16 补审修）：原来脚本会崩掉、被 bench/run.py 记成 error 排除在成功率之外。天枢网关对后端出错会重试 3 次，B0 不重试；E2 报告要按档列出后端出错的次数。
