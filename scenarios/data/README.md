# 场景二：并行数据分析

规划书 9.1.2 节。一个 Coordinator 把分析问题拆成 3 到 5 个子问题，派给 Analyst 并行处理（各自写 Python 算数据），
Reporter 汇总成报告。特点是**宽**：并行度高，所有 Agent 共用同一大段数据说明，最能体现上下文共享和资源准入。
**报告里能找到每一个标准答案数字才算成功。**

负责人：安南。

## 目录

```
scenarios/data/
├── datasets/penguins.csv   数据：帕尔默企鹅，344 行，CC0（来源和 MD5 写在 penguins.md 里）
├── datasets/penguins.md    数据说明：列的含义、单位、缺失值、约定。所有 Agent 共用的那一大段
├── roles.py                三个角色的说明、工具表、任务和子问题标记、解析子问题（天枢版和 B0 共用）
├── gen_scripts.py          由 SPECS 生成 tasks/*/task.json 和模拟服务剧本 tools/scripts/data_*.json
├── check.py                判分：报告里找全 expected 的数字
├── tasks/<任务 ID>/task.json
└── tests/
```

## 任务格式

```jsonc
{
  "id": "data-001",
  "dataset": "penguins",                    // datasets/ 下的 <名字>.csv 和 <名字>.md
  "question": "三种企鹅的体型有什么差别？哪一种最大？",
  "subquestions": ["每个物种的平均体重（克）是多少？", "..."],   // 参考拆法，3 到 5 个；模拟服务的 Coordinator 按它回复
  "expected": [{"sub": 1, "label": "Adelie 平均体重（克）", "value": 3700.66}, "..."],
  "timeout_s": 600
}
```

`expected` 不手写：`gen_scripts.py` 给每个子问题配一段只用标准库的参考代码，在数据上真的跑一遍，输出就是标准答案。
改了 SPECS 或数据以后运行 `python3 scenarios/data/gen_scripts.py`，测试会检查生成物是不是最新的。

判分（`check.py`）：取出报告里的全部数字，每个标准答案都要有一个数字和它相差不超过 0.051
（答案保留两位小数，少写一位也算对；可以带千分位逗号）。计数这类小整数可能被别处的同一个数字碰巧命中，判分偏宽，用的时候心里有数。

现在有 5 个任务（data-001 到 data-005：体型、岛屿分布、性别差异、年份变化、喙形与体重），共 17 个子问题。

## 消息布局（天枢版和 B0 一致）

| Agent | 历史 |
|---|---|
| Coordinator | 系统说明 → 数据说明 → `【任务：id】\n分析问题：…` |
| Analyst k | 系统说明 → 数据说明 → `【任务：id】【子问题：k】\n子问题：…` |
| Reporter | 系统说明 → `【任务：id】\n分析问题：…` → 每个子问题一条 `子问题 k：…\n<Analyst 的结论>` |

数据说明在天枢版里是一个共享段（只存一份，各 Agent 映射同一个句柄），在 B0 里每个 Agent 各复制一份。

## 两种跑法

- **B0**（LangGraph 版）：`python3 scenarios/b0/data.py --task data-001`，见 `scenarios/b0/README.md`。
- **天枢版**：`python3 scenarios/data/run.py --task data-001 [--sock PATH] [--header] [--keep] [-v]`。
  三个 Agent 程序在 `agents/`（`coordinator.py`、`analyst.py`、`reporter.py`），照场景一的写法用 SDK 写，
  提示词、工具表从 `roles.py` 取。tianshud 要配好模拟服务，剧本同 B0（`tools/scripts/data_*.json`）。

## 天枢版怎么协作

1. `run.py` 把 `<数据集>.csv` 和 `<数据集>.md` 放进工作目录，提交任务，任务由 Coordinator 接手。
2. Coordinator 把数据说明建成**共享段**（`kind=shared`），分析问题建成 task 段，调模型拆出子问题，
   派生 Reporter 和 N 个 Analyst（`inherit_ctx=False`，各自的视图从自己的系统说明开始），队伍名单放黑板。
3. Coordinator 先告诉 Reporter「共 N 个子问题」（带分析问题段的句柄），再给每个 Analyst 发子问题，
   消息只带数据说明的句柄，正文不复制（7.2 节）。
4. Analyst 映射数据说明、写子问题，用 `bash` 跑 Python 算完，把「子问题 k：…＋结论」建成 task 段，只把句柄发给 Reporter，然后退出。
5. Reporter 收齐 N 份，按编号依次映射进视图，调模型写报告，报告放上黑板（`data-report-<Coordinator ID>`），告诉 Coordinator 后退出。
6. Coordinator 回收子 Agent 后退出；`run.py` 从黑板取报告判分。Reporter 没交报告就退出时，Coordinator 不再干等。

测试 `tests/test_data_run.py` 用场景一的假 tianshud 把 5 个任务从头跑到尾，并检查：数据说明只有一个段、
Coordinator 和每个 Analyst 映射同一个句柄；视图布局和 B0 一致；各角色的模型调用次数和 B0 相同。

`msg_bytes`（实验 E5）：每个 Agent 记下自己发出的消息正文加句柄 ID 的字节数，退出前放上黑板
（`data-bytes-<Agent ID>`），`run.py` 汇总。口径和 B0 对齐，只计 Coordinator → Analyst 的派活和
Analyst → Reporter 的结论；段正文不复制，所以不计。

真 tianshud（12-03）：在 openEuler 虚拟机上，用 M1 联调的集成树（main 加 !18、!19、!25）配模拟服务，5 个任务全部跑通，
报告答全，Agent 数 5 到 6 个，`msg_bytes` 740 到 1098 字节。共享段、句柄授权（!19）、总线、黑板都走的是真 daemon。
但 Analyst 的 `bash` 没有真正执行：当时 `policies/` 里还没有这三个角色的能力表（现已起草，见 !29，待王浩审定），也还没有受限执行器，
工具调用被拒以后，模拟服务的剧本照样给出结论，所以答案数字来自剧本。用真模型跑之前要等执行器。

12-04 补上了 Analyst 的受限执行（`an/wh-analyst-bash`，issue #7 第一块）：`configs/m1.yaml` 下 analyst 的
`python3 - <<'EOF'` 在 bwrap 里真正执行，任务目录只读挂成 `/work/repo`、无网络、`/tmp` 私有，有内存、CPU、输出上限。
所以 `run.py` 的工作目录改名为 `repo`（受限执行器认 `<m1_workroot>/<任务>/repo`）。在 openEuler 上验收：

```bash
make build && scripts/data-accept.sh --verify   # root；和别人共用机器时外面套 flock
```

`--verify` 用 `gen_verify.py` 生成的验证剧本：Analyst 要在上下文里看到脚本真正算出的输出行才给结论，
Reporter 要看到全部正确结论才写报告，所以判分通过就说明数字来自沙箱里的执行。去掉 analyst 的 `bash` 权限作对照，5 个任务全部判失败。
