# 画图脚本

每张图一个脚本，命名为 `<实验>_<内容>.py`（例如 `E2_tokens.py`），只读 `collect.py` 汇总出的 CSV（默认 `bench/results/results.csv`），输出 PDF 和 300 dpi 的 PNG 到 `bench/results/figs/`。`make bench` 最后一步调 `make_all.py` 画全部图；只想重画就 `make plots`，单画一张就 `python3 bench/plots/E2_tokens.py`。

统一风格（规划书 9.7、11.3 节）由 `plotkit.py` 管（不叫 common.py，免得和场景一的 `agents/common.py` 在同一个 pytest 进程里串模块）：白底，字体 Noto Sans CJK SC，一种主色加灰阶（主色给排在最后的配置，也就是「天枢完整」，对照组用灰色），图里不写标题（标题写在文档的图注里），误差线是多次运行的标准差；成功率这类比率先按种子算，再对种子求标准差。`status` 不是 `ok` 的运行不进图。

| 脚本 | 读哪些列 | 画什么 |
|---|---|---|
| `E1_makespan.py` | `makespan_s`、`oom`，可选 `n_agents` | 各调度配置的总完成时间和 OOM 次数；`n_agents` 有几档时横轴是 N |
| `E2_tokens.py` | `tokens_prompt`、`tokens_cached` | 每个任务的 prompt token，按缓存命中、未命中堆叠，柱顶写命中率 |
| `E2_cost.py` | `cost_cny`、`success` | 每个任务的费用和任务成功率 |
| `E3_startup.py` | `start_latency_ms`、`mem_mb` | 各级沙箱的启动延迟（对数轴）和内存 |
| `E4_recovery.py` | `config`（前缀 tianshu-、b0-、b0r- 分档）、`scenario`、`fault_prob`（旧名 `fault_p`）、`success_rate`（没有就用 `success`）、`recovery_s_mean`、`blast_radius` | 三档、两个场景下故障概率对成功率、恢复时间、爆炸半径的影响 |
| `E5_bytes.py` | `bytes`、`tokens` | 传消息和传句柄的传输量（对数轴） |
| `E6_block.py` | `block_rate`、`false_block_rate` | 拦截率和误拦率 |
| `E7_overhead.py` | `latency_us`、`makespan_s` | 空操作调用延迟；开关探针的场景总时间 |
| `E8_scale.py` | `n_agents`、`throughput`、`cpu_pct`、`rss_mb` | 吞吐和 tianshud 的 CPU、内存随 N 的变化 |

实验的命令只要在输出里带上这些列名（CSV 表头或 JSON 行），`run.py` 会把它们原样写进 `runs.csv`。新加一张图：照着某个脚本写 `EXP`、`NAME`、`draw(rows)`，`make_all.py` 会自动找到它。
