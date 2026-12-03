# 场景三：合成负载生成器（第 2 周）

规划书 9.1.3 节。用生成器造出可控的多 Agent 负载，专门做机制实验和扩展性实验：E1（调度）、E4（容错）、E8（扩展性）。它不追求真实，追求**可控和可复现**：负载只由配置和种子决定，同一个种子两次生成的 JSON 逐字节相同，发给模型的文字也只由种子、节点和步号决定。

负责人：安南。

## 文件

| 文件 | 做什么 |
|---|---|
| `gen.py` | 生成负载（JSON），打印统计：层宽、边数、平均扇出、关键路径估计、峰值内存、指纹 |
| `agent.py` | 每个 Agent 跑的程序：照负载里自己那个节点的描述，一步一次模型调用加一次工具动作，到点注入故障 |
| `run.py` | 把负载的每个节点提交成一个 tianshud 任务（带依赖、`est`、`demand`），等全部结束，输出一行 CSV |
| `tests/test_synth.py` | 可复现、DAG 形状、前缀比例、故障概率；用模拟服务和假 tianshud 端到端跑一份小负载 |

## 负载长什么样

```
Agent 数 N 分成若干层，第 k 层的宽度正比于 fanout^k（每层至少一个）
第 0 层 ── 没有依赖
第 k 层 ── 依赖上一层的一个主父节点；按 extra_dep_prob 再依赖上一层另一个节点
每个节点：
  系统前缀 prefix_tokens 个 token：其中 shared_ratio 的比例所有 Agent 共用（建成 shared 段），其余各不相同
  steps_min 到 steps_max 步，每步：
    追加 prompt_tokens 个 token 的新输入，调一次模型，要 output_tokens 个 token 的输出（都按对数正态抽）
    一次工具动作，按 tool_mix 抽：cpu（耗 CPU 时间，指数分布）、mem（申请并写满若干 MB，持有 0.1 秒）、sleep
  按 fault_prob 注入一个故障，按 fault_mix 抽：crash（退出码 3）、oom（一直申请内存直到被杀）、hang（睡 hang_s 秒）
  est：按模拟服务的耗时估计要跑多久（秒）；demand：cpu（有 CPU 计算时为 1）、mem（字节，64 MB 加最大的一次申请）
```

全部参数见 `gen.py` 的 `Config`，命令行用 `--字段名`（下划线换成连字符）覆盖，字典类参数给 JSON，例如 `--tool-mix '{"cpu": 1}'`。

模型输出的长度靠 `tools/mock_llm.py` 的「【输出：N】」标记控制：没有剧本规则命中、最后一条消息里有这个标记时，模拟服务回 N 个 token 的填充文字。所以场景三的模拟服务**不需要剧本**。

工具动作在 Agent 自己的进程里做，也就在它的 cgroup 里，调度器、PSI 和内存准入都能看到它的资源占用。它不经过 `/tool` 接口：这里要的是可控的资源消耗，不是沙箱（沙箱的开销在 E3 单独测）。

## 预设

| 预设 | 用在哪 | 要点 |
|---|---|---|
| `smoke` | 单元测试、冒烟 | 10 个 Agent，三层，一两步，几十毫秒的工具动作；故障只有 crash |
| `default` | 平时试跑 | 20 个 Agent，四层，扇出 2 |
| `e1` | E1 调度 | 50 个 Agent，六层，CPU 500 ms、内存 64–512 MB，突出关键路径和准入的差别；内存容量各档在 tianshud 那边设 |
| `e4` | E4 容错 | 30 个 Agent，`--fault-prob` 取 0、0.05、0.1、0.2 |
| `e8` | E8 扩展性 | 每个 Agent 轻量，`--n-agents` 取 10、50、100、200，压的是 tianshud 本身 |

```bash
.venv/bin/python scenarios/synth/gen.py --preset e8 --n-agents 200 --seed 1 --stats
# {"n_agents": 200, "layers": 5, "widths": [...], "avg_fanout": ..., "critical_path_s": ..., "digest": "..."}
.venv/bin/python scenarios/synth/gen.py --preset e1 --seed 1 -o /tmp/e1.json   # 写出负载文件
```

## 在天枢上跑

```bash
# 1. 模拟模型服务（不需要剧本；做机制实验时保留延迟模拟，不加 --no-delay）
.venv/bin/python tools/mock_llm.py --port 8900
# 2. tianshud，模型后端指向上面的模拟服务
# 3. 跑一份负载，输出一行 CSV（列名照 bench/collect.py 的 COLUMNS，末尾加 EXTRA 几列）
.venv/bin/python scenarios/synth/run.py --preset e8 --n-agents 50 --seed 1 --exp E8 --config full --header
.venv/bin/python scenarios/synth/run.py --workload /tmp/e1.json --exp E1 --config fcfs   # 用现成的负载文件
```

`run.py` 按层把节点提交成任务，任务程序是 `agent.py`（`POST /v1/tasks` 的 `program` 字段，真 tianshud 要求 root 对端），先后由调度器决定。依赖失败的任务永远起不来，记为「受阻」；超时（默认关键路径估计的 10 倍，至少 60 秒）就把还活着的 Agent kill 掉。

CSV 末尾多的几列：`n_agents`、`n_done`、`n_failed`、`n_blocked`、`faults`（注入了几个故障）、`layers`、`fanout`、`shared_ratio`、`workload`（负载的指纹，核对两次运行是不是同一份负载）、`n_timeout`（超时时还没结束、依赖却都已完成的节点，比如挂住的；它们的下游算受阻）。`success` 是全部节点都 DONE 才算 1；E4 要看成功率时用 `n_done / n_agents`。`p95_latency_ms` 还空着：每次调用的延迟要从网关或 `/v1/events` 取，和场景一一样还没接。

tianshud 没接通的时候，可以用场景一测试里的假 tianshud 演示（它认任务依赖，但没有准入、优先级和 cgroup，依赖满足就立刻启动）：

```bash
.venv/bin/python tools/mock_llm.py --port 8900 --no-delay &
.venv/bin/python scenarios/swe/tests/fake_tianshud.py --sock /tmp/ts.sock --llm http://127.0.0.1:8900/v1 &
.venv/bin/python scenarios/synth/run.py --preset smoke --sock /tmp/ts.sock --header
```

## 注意

- `oom` 故障一块 64 MB 地申请，直到 `oom_mb`（默认 2048）为止。tianshud 给的内存配额要小于它才会真的触发 OOM；没有配额时它会真的吃掉这么多内存，然后按崩溃退出。所以**没有内存上限的环境不要开 oom 故障**（`smoke` 预设只注入 crash）。
- `cpu` 动作按本线程的 CPU 时间计，和别人争 CPU 时墙钟会变长，这样调度策略的差别才看得出来；`sleep` 不占 CPU。
- 文字内容按模拟服务的算法凑 token 数（ASCII 每 4 个字符算 1 个 token）。接真模型（vLLM）时 token 数会对不上，场景三本来就只打模拟服务（规划书 9.4 节：机制实验用模拟服务）。
