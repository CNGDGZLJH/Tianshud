# 场景一：多 Agent 修 bug

## 任务格式（草案，第 0 周定稿）

每个任务一个目录 `tasks/<id>/`：

```
task.json       {"id": "...", "repo": "库名@版本", "issue": "像真实用户写的问题描述", "timeout_s": 1800}
bug.diff        注入 bug 的改动（打在干净的库上）
hidden_test.py  隐藏测试：打上 bug.diff 后失败、撤销后通过；Agent 看不到
```

每个任务都要人亲手验证一遍：打上改动跑隐藏测试，确认失败；撤销改动再跑，确认通过。
