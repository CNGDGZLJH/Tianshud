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
| （待添加） | | | |
