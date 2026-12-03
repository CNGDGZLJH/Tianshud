# 场景一：多 Agent 修 bug（主场景）

规划书 9.1.1 节。四个角色协作修复 Python 仓库里的 bug：Planner 读 issue、定位文件、拆任务；Coder 改代码；Tester 写测试、跑测试；Reviewer 审补丁，不通过就打回。**隐藏测试全部通过才算修复成功**，Agent 看不到隐藏测试。

负责人：安南。

## 任务格式（第 0 周定稿，2026-11-18）

```
scenarios/swe/
├── repos/<库名>/          被修的库：一个干净的源码快照（纯 Python、中小型）
├── tasks/<任务 ID>/
│   ├── task.json          任务描述（字段见下表）
│   ├── bug.diff           注入 bug 的改动，unified diff，路径相对库的根目录（`git apply -p1`）
│   └── hidden_test.py     隐藏测试（pytest）：干净的库上通过，打上 bug.diff 后失败
├── validate.py            校验全部任务
└── tests/                 validate.py 的测试
```

`task.json` 的字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | 字符串 | 任务 ID，和目录名一致，例如 `minicalc-003` |
| `repo` | 字符串 | `repos/` 下的库名 |
| `issue` | 字符串 | 像真实用户写的问题描述：**只描述现象，不提示位置** |
| `bug_type` | 字符串 | `边界条件`、`比较符号`、`默认参数`、`异常处理`、`类型转换`、`其他` 之一（9.7 节要求改动类型多样） |
| `hidden_test` | 字符串 | 隐藏测试的文件名，一般是 `hidden_test.py` |
| `timeout_s` | 整数 | 这个任务允许的最长时间（秒） |

跑一个任务时，场景代码把 `repos/<repo>` 复制到工作目录、打上 `bug.diff`，把 `issue` 交给 Planner；Agent 结束后，在库外跑隐藏测试判定成败。

## 新增任务的流程

1. 选库：中小型、纯 Python、依赖少、测试跑得快。源码快照放进 `repos/<库名>/`，在下面的「第三方代码」表里写明来源、版本和许可证（规划书 11.1 节要求注明出处）。
2. 造 bug：可以用 9.7 节的提示词让 LLM 批量生成（diff、issue、隐藏测试）。
3. **每个任务都必须过校验**：

   ```bash
   .venv/bin/python scenarios/swe/validate.py            # 全部任务
   .venv/bin/python scenarios/swe/validate.py <任务 ID>   # 只校验一个
   ```

   它自动检查：字段齐全；干净的库上隐藏测试通过；打上 `bug.diff` 后隐藏测试失败。不合格的任务不能进任务集。
4. 人再读一遍 `issue`：不能泄露文件名、函数名、行号这类位置信息。

## 规模目标

| 时间 | 任务数 |
|---|---|
| 第 1 周（M1） | 5 个 |
| 第 2 周（M2） | 20 个以上 |
| 可选 | SWE-bench Lite 子集 5 到 10 个（挑环境好装的） |

`tasks/example-001` 和 `repos/minicalc` 只用来演示格式、测试校验脚本，不算进正式任务集。

## 第三方代码

| 库 | 版本 | 来源 | 许可证 |
|---|---|---|---|
| humanize（`repos/humanize/`） | 4.12.3 | PyPI 源码包 `humanize-4.12.3.tar.gz` 的 `src/humanize/`（去掉翻译目录 `locale/`） | MIT，原文见 `repos/humanize/LICENCE` |
| toolz（`repos/toolz/`） | 1.0.0 | PyPI 源码包 `toolz-1.0.0.tar.gz` 的 `toolz/`（去掉自带测试 `tests/`） | BSD 3-Clause，原文见 `repos/toolz/LICENSE.txt` |
| inflection（`repos/inflection/`） | 0.5.1 | PyPI 源码包 `inflection-0.5.1.tar.gz` 的 `inflection/`（单文件，去掉自带测试 `test_inflection.py` 和文档） | MIT，原文见 `repos/inflection/LICENSE` |

`repos/` 下的第三方代码保持原样，`pyproject.toml` 里把它排除在 ruff 检查和格式化之外。

## 任务集（M2，20 个）

三个库、六种改动类型：边界条件 4 个，默认参数 4 个，比较符号、异常处理、类型转换、其他各 3 个。前 5 个是 M1（11.29）的，其余 15 个第 2 周（12.03）加。

| 任务 | 库 | 类型 | 现象 |
|---|---|---|---|
| `humanize-001` | humanize | 比较符号 | `naturalsize(1000)` 显示成 `1000 Bytes` |
| `humanize-002` | humanize | 类型转换 | `naturalsize("1536.5")` 抛 `ValueError`（剧本里打回一次） |
| `humanize-003` | humanize | 边界条件 | `ordinal(13)` 得到 `13rd` |
| `humanize-004` | humanize | 边界条件 | `natural_list` 三项以上丢掉倒数第二项 |
| `humanize-005` | humanize | 比较符号 | `apnumber(0)` 得到 `'0'` 而不是 `'zero'` |
| `humanize-006` | humanize | 异常处理 | `apnumber('foo')` 抛 `ValueError` |
| `humanize-007` | humanize | 默认参数 | `naturalday` 默认显示成 `05 Mar` |
| `humanize-008` | humanize | 类型转换 | `intcomma('1234.5')` 丢了小数（剧本里打回一次） |
| `humanize-009` | humanize | 比较符号 | `clamp` 等于上限也加 `>` |
| `toolz-001` | toolz | 异常处理 | `get_in` 下标越界不返回默认值 |
| `toolz-002` | toolz | 默认参数 | `get` 取不到值时不报错、返回 `None` |
| `toolz-003` | toolz | 异常处理 | `tail` 对生成器抛 `TypeError` |
| `toolz-004` | toolz | 边界条件 | `partition_all` 对列表分组时最后一组少元素 |
| `toolz-005` | toolz | 默认参数 | `update_in` 缺键时交给 `func` 的是 0 |
| `toolz-006` | toolz | 边界条件 | `take_nth` 跳过第一个元素 |
| `toolz-007` | toolz | 类型转换 | `topk` 的 `key` 传下标时报错 |
| `toolz-008` | toolz | 其他 | `merge_with` 不接受字典列表 |
| `inflection-001` | inflection | 默认参数 | `parameterize` 默认用下划线分隔 |
| `inflection-002` | inflection | 其他 | `underscore('Area51Controller')` 数字后不加下划线 |
| `inflection-003` | inflection | 其他 | `pluralize('Sheep')` 得到 `Sheeps` |

每个任务都过了 `validate.py`，另外逐个确认过打上 `bug.diff` 后是功能出错（隐藏测试里有通过也有失败），不是导入就失败。`tests/test_run.py` 的 `TASKS` 直接取 `tasks/` 下除 `example-001` 以外的全部任务，并检查任务数不少于 20、六种类型齐全、每个任务都有剧本。

issue 里出现的只是用户调用的公开函数（和 `example-001` 一样），不出现文件名、模块路径和行号；测试 `test_issues_do_not_leak_location` 检查文件名和模块名（按整词查，`apnumber` 里含有 `number` 不算）。

## 四个角色（`agents/`）

照规划书代码 3.2 用 SDK 写：模型调用 `me.llm`、工具调用 `me.tool` 都陷入 tianshud。角色之间经通信总线协作（第 7 章）：

```
Planner ──派活──▶ Coder ──补丁──▶ Tester ──测试结果──▶ Reviewer
   ▲                ▲                                     │
   └────通过/放弃────┼─────────────────────────────────────┤
                    └──────────────打回────────────────────┘
```

- **Planner**（`planner.py`）：由 tianshud 按任务启动，`me.task()` 读 issue；用 `list_dir`、`grep`、`read_file` 定位，写出计划；`me.spawn` 派生另外三个角色，把队伍名单写上黑板（`swe-team-<Planner ID>`，`cas`）；给 Coder 发消息派活，等 Reviewer 的结论；最后给三个子 Agent 发「收工」并 `wait` 回收。
- **Coder**（`coder.py`）：`bash` 里 `git apply` 打补丁，`git diff` 取出补丁，补丁的结果句柄发给 Tester。
- **Tester**（`tester.py`）：针对 issue 写检查脚本并用 `bash` 跑，测试输出的句柄连同补丁发给 Reviewer。
- **Reviewer**（`reviewer.py`）：审补丁和测试结果。「通过」告诉 Planner；「打回」把审查意见存成段，经信箱发回 Coder 重做；打回超过 3 次告诉 Planner 放弃。

消息正文只放一句话，issue、计划、补丁、测试输出都放在段里，消息只带段 ID（7.2 节句柄传递）。

## 模拟服务的剧本

`tools/scripts/swe_<角色>.json`，每个角色一个文件，由 `gen_scripts.py` 生成（不要手改；新增任务在它的 `SPECS` 里加一项再运行）。每个任务一条规则，按「【角色：…】」「【任务：…】」两个标记匹配，第几条回复由对话里已有几条 assistant 消息决定，所以几个任务并发跑也是确定的。Coder 的补丁由 `bug.diff` 反推，模拟服务下全部任务都能修好；`humanize-002`、`humanize-008` 故意让 Coder 第一次只修一半，Reviewer 打回一次。

## 跑一个任务

```bash
# 1. 模拟模型服务，载入四个角色的剧本
.venv/bin/python tools/mock_llm.py --port 8900 --no-delay \
    --script tools/scripts/swe_planner.json --script tools/scripts/swe_coder.json \
    --script tools/scripts/swe_tester.json --script tools/scripts/swe_reviewer.json
# 2. tianshud（模型后端指向上面的模拟服务）
# 3. 跑任务，输出一行 CSV（列名照 bench/collect.py 的 COLUMNS，末尾加 task、n_agents）
.venv/bin/python scenarios/swe/run.py --task humanize-001 --header
```

`run.py` 把库复制到临时目录、打上 `bug.diff`、提交成 git 快照，向 tianshud 提交任务，等任务结束，再在库外跑隐藏测试判定 `success`。

tianshud 还没接通的时候，可以用测试里的假 tianshud 演示（**只用于测试和演示**：没有 cgroup、沙箱和身份检查，工具直接在工作目录里执行）：

```bash
.venv/bin/python scenarios/swe/tests/fake_tianshud.py --sock /tmp/ts.sock --llm http://127.0.0.1:8900/v1 &
.venv/bin/python scenarios/swe/run.py --task humanize-002 --sock /tmp/ts.sock --header
bin/tsctl -sock /tmp/ts.sock ps
```

`tests/test_run.py` 就是这样把 20 个任务各跑一遍，检查隐藏测试通过、4 个 Agent 都经过 READY、THINKING、WAITING、EXITED，打回重做能走通，剧本里没有的任务最后判失败。

## 接入 tianshud 还差什么（2026-11-29）

场景一在真 tianshud 上从头跑到尾，还要下面几样（括号里是负责人）。第 1 项不做，Planner 起不来：

1. **任务启动 Agent 程序**（刘金河）：`cmd/tianshud` 的 `taskStarter` 现在给任务起 `sleep`。`run.py` 在 `POST /v1/tasks` 里多带了 `program`（Agent 程序的 argv）和 `workdir`（库的工作目录）两个字段，需要 tianshud 照 `program` 启动、把 ACB 的 `task_id` 设成这个任务、任务的 `agent_id` 回填。这两个是新加的请求字段，要三人同意后写进 `docs/api.md`。
2. **工具**（王浩）：现在只装配了 `read_file`，而且只能读启动时 `-tool-input` 指定的文件。场景一要 `list_dir`、`grep`、`read_file`、`bash`，在 `workdir`（沙箱里的 `/work/repo`）里执行；`policies/` 里还要有 planner、tester、reviewer 的能力表（现在只有 coder）。`bash` 在 coder 能力表里是 L3，M1 用 L1 跑需要在能力表里调。
3. **状态联动**（刘金河）：总线的等待回调把 Agent 从 THINKING 改成 WAITING；Agent 在 READY 时调 `recv`，按表 3.1 READY 不能直接到 WAITING，状态不变。`tsctl ps` 要看到 WAITING，需要 `/llm` 结束时 Agent 留在 THINKING，或者表 3.1 补 READY→WAITING 的边。

已经解决的（`an/gateway`，MR !15，未合并）：`/v1/agents/{id}/llm` 和 `/v1/ctx/*` 已接通，模型回复存成历史段追加进视图，回复是 JSON `{"tool": 名字, "args": {...}}` 时视为工具调用，和这里的剧本一致；tianshud 给 Agent 进程设了 `TIANSHU_AGENT_ID`。通过 refs 发给别人的段（issue、计划、审查意见）用 `kind="task"` 新建，因为 `history` 是私有段，7.2 节规定默认不允许分享。
