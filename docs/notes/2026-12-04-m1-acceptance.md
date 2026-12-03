# M1 场景一真机验收

2026-12-04，在 openEuler 上以 c5f2116 为基线运行 `sudo bash scripts/m1-accept.sh`。本轮使用真实 tianshud、mock LLM 和 bwrap L1 工具。

操作者回贴的结果中，humanize-001、humanize-002、humanize-003、toolz-001、toolz-002 均为 PASS。每项都满足隐藏测试通过、四个 Agent 参与、任务状态 DONE。子角色从自己的角色提示开始，通过消息句柄映射任务所需的上下文。

真机保留的原始记录目录为 `/var/tmp/tianshu-m1.Jpil6KZV`。
