# A 线收尾验收

## 调度与通信真机测试

在空闲的 openEuler 测试机接电运行。确认当前没有挂载 sched_ext 策略，环境中可用 `taskset`、Python 3 和 `stress-ng`。各测试使用专用 cgroup。CPU 对照会暂时切换整台测试机的调度器。若内核配置为 `CONFIG_PSI_DEFAULT_DISABLED=y`，启动时追加 `psi=1`，并确认 `/proc/pressure/memory` 和 `/sys/fs/cgroup/memory.pressure` 可读。通过 GRUB 临时编辑的参数仅对本次启动有效。

```bash
set -o pipefail
make build && make scx &&
  sudo env TIANSHU_SCX_LOADER="$PWD/bin/scx_tianshu" \
    go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestCloseout' 2>&1 | tee closeout-itest.log
```

核对每条子测试的 `PASS`、`FAIL` 或 `SKIP`。图 4.2 使用真实 `sleep` 进程，对比 FIFO 和关键路径。内存测试以 2 GiB 需求提交 20 个轻量任务，验证 8 GiB 准入预算下最大运行数。PSI 测试在专用 cgroup 内施压，记录停止准入、挂起和恢复。CPU 测试将 1 个关键进程和 10 个后台进程绑在同一核，对比关键进程耗时。信箱测试通过内存总线和真实 Agent cgroup 核对三次派工、回复和等待期间的 CPU 增量，消息操作由测试进程发起，HTTP/SDK 场景验收另行记录。

M0 的 `scx_simple` 独立验收在空闲测试机执行。使用团队已有的上游构建产物，在前台运行，另开终端读取 `/sys/kernel/sched_ext/state` 和 `/sys/kernel/sched_ext/root/ops`，记录 `enabled` 及实际策略名。结束加载器后确认状态回到 `disabled`。将表 2.1 和 ACB 的[冻结基线](../decisions.md)交三位负责人确认，记录确认人和日期。

### 2026-12-04 openEuler 真机记录

- `TestCloseoutFigure42` 通过。FIFO 8.210 秒，关键路径 7.158 秒。
- `TestCloseoutMemoryAdmission` 通过。20 个任务全部完成，最大同时运行 4 个，耗时 5.258 秒。
- `TestCloseoutCPUCompetition` 通过。默认调度器 4.436 秒，天枢 sched_ext 1.901 秒。该数字来自一次单核对照。
- `TestCloseoutMailboxFanout` 复验通过。三个 Coder（`a-2`、`a-3`、`a-4`）在 WAITING 采样窗口内的 CPU 增量均为 0 µs，Planner 收齐三条回复。
- `TestCloseoutRealPSI` 复验通过，耗时 28.051 秒。内核 `6.18.48-schedx2` 使用 `CONFIG_PSI=y` 和 `CONFIG_PSI_DEFAULT_DISABLED=y`。首次启动缺少 `psi=1`，压力文件未出现。为该次启动添加 `psi=1` 后，`/proc/pressure/memory` 和 cgroup 的 `memory.pressure` 均可读。使用 `stress-ng 0.21.01-1.oe2609` 施压时，`some avg10` 峰值为 41.24%，21:41:24 挂起 Agent，此时测试任务未获准入。21:41:46 压力回落后，Agent 恢复且测试任务获准入。

## 调度配置和估计

`capacity` 支持 `mem`、`cpu`、`llm`、`kv`、`vm`。单位分别为字节、等效核数、每秒模型调用数、token 数、microVM 数。省略字段使用原默认值，显式零表示该维度的准入预算为零。常规模式按角色持久化成功任务耗时和 Agent 峰值内存，耗时估计参与排序。提交任务时若内存需求为零且已有角色样本，取峰值估计的两倍作为准入预算和 Agent 内存上限。显式的正内存需求保持原值。峰值来自 Agent cgroup。E1/E8 实验模式沿用原有估计口径。

## E1 分段补测

[恢复的种子 1 汇总](w4-data/E1-timing-seed1.csv)覆盖 16 个配置、480 个任务，模型和工具各 1704 个样本。50 个 Agent、512 MiB 下，关键路径组和准入组的提交到程序启动中位数分别为 42.91 秒和 215.87 秒。模型调用和工具执行的中位数分别约 2.49 秒和 148 毫秒。恢复表的执行器来自每组配置，实际执行器需用原守护进程日志核对。此前 !62 的 E1 80 轮与 E8 20 轮保留为端到端结果。

将 `TIANSHU_BENCH_PYTHON` 指向已安装项目开发依赖的 Python 解释器，例如仓库内 `.venv/bin/python` 的绝对路径。实验结果写入工作区下的 `bench/results/e1-timing-closeout/E1/`。

```bash
sudo "$TIANSHU_BENCH_PYTHON" -u \
  bench/run.py --exp E1 --seeds 2,3,4,5 --date e1-timing-closeout
```

断点续跑加 `--resume`，并再次指定相同日期和种子。核对每轮 `success`、`timed_tasks`、`enforcer` 和各段样本数。排队区间从客户端提交前到 Agent 首次进入程序，包含依赖等待、准入和启动。模型和工具按最终成功执行轮次统计。各 Agent 样本可在墙钟上重叠。

## 团队交付

12 月 17 日三人按答辩计划彩排，记录每段耗时和问题。12 月 21 日录制 A 线生命周期、通信及调度片段。12 月 22 日参加计时试讲。提交前在干净提交和新 openEuler 环境核对构建、从零复现、图表重生成和核心包覆盖率。

```bash
sudo go test -tags itest -count=1 -cover ./internal/{acb,cgroup,lifecycle,lifecycle/supervisor,sched,bus,store} ./cmd/tianshud
```

## 验收记录模板

每轮填写日期、系统与内核版本、提交号、工作区状态和执行人。调度与通信附 `closeout-itest.log`，补记各用例的 PASS、FAIL 或 SKIP。`scx_simple` 附挂载前、挂载时和卸载后的状态。接口冻结由刘金河、王浩、安南分别确认表 2.1 和 ACB 字段及语义，再将确认日期写入决策记录。

彩排记录参加人、各段实测时长、失败项和负责人。提交前记录新机部署用时、核心包覆盖率及至少三张图的复现命令和输出路径。

2026-12-07 用户在 openEuler 真机以 root 复验：监督树覆盖率 79.7%，守护进程覆盖率 71.1%，两包均为 `ok`，没有 FAIL。本次启动已启用 PSI。socket 提交、任务完成、关闭及重启读取持久化结果连续三次通过。非 root `make check` 通过：golangci-lint 0 issues，Python 115 passed、7 skipped；连接清理回归测试通过五次竞态检测。以上测试对应提交前工作区，未作为新机从零复现记录。

较早 root 全包采样：ACB 100.0%、cgroup 67.7%、生命周期 64.3%、调度 65.3%、总线 84.5%、存储 68.2%。这些数字与本次两包复验来自不同轮次；最终发布仍需在同一提交上完整复验。
