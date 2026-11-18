# 天枢 TianShu

**让智能体成为操作系统的一等公民。**

天枢是面向多智能体的操作系统级执行时（Agent Runtime），参加 2026 全国大学生计算机系统能力大赛操作系统设计赛（功能挑战赛道）。它以守护进程 `tianshud` 的形式运行在 openEuler 上：向上给 Agent 提供类似系统调用的接口（创建、等待、调用模型、调用工具、收发消息），向下把这些请求落实到 cgroup v2、eBPF（sched_ext、LSM、跟踪点）和 KVM 等内核机制上。

> Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备。

> **当前状态：工程骨架（第 0 周）。** 各模块的接口和桩已就位，HTTP 接口都返回 501，功能按里程碑逐步实现。

## 架构

```
应用        Planner   Coder   Tester   Reviewer   Analyst
适配        Python SDK · LangGraph 适配 · AutoGen 适配 · 命令行 tsctl
tianshud   控制面：生命周期(ACB、监督树) · 调度器(DAG、准入) · 上下文管理器 · 通信总线
           执行面：沙箱管理(进程级、microVM) · 策略引擎 · 模型网关 · 观测
openEuler  cgroup v2 · sched_ext · eBPF LSM 与跟踪点 · Landlock 与 seccomp · KVM
```

## 环境要求

- openEuler 24.03 LTS 系列（开发也可以在别的 Linux 上做，内核特性以 `scripts/env-check.sh` 的体检结果为准）
- Go 1.22 以上、Python 3.11 以上、make、git
- 内核特性（集成测试和实验需要）：cgroup v2、BTF、sched_ext（6.12+，见 `docs/decisions.md` 的内核路线）、BPF LSM、Landlock、KVM

## 五分钟上手

```bash
make setup     # 第一次：建 .venv、装开发依赖和 git 钩子、检查提交签名
make build     # 编译到 bin/
make test      # 单元测试（不需要 root）
make run       # 起模拟模型服务和 tianshud（开发配置，socket 在 run/tianshud.sock）

# 另开一个终端
bin/tsctl -sock run/tianshud.sock health
curl --unix-socket run/tianshud.sock http://x/v1/agents/1    # 现在返回 501
```

全部目标见 `make help`。复现实验用 `make bench`（第 9 章，开发中）。

## 目录

| 目录 | 内容 | 负责 |
|---|---|---|
| `cmd/tianshud`、`cmd/tsctl` | 守护进程、命令行 | 刘金河 |
| `internal/acb`、`lifecycle`、`sched`、`cgroup`、`bus`、`store`、`api`、`config` | ACB 与状态机、生命周期与监督树、调度、cgroup、通信、存储、HTTP 接口、配置 | 刘金河 |
| `internal/sandbox`、`policy`、`obs`、`guest/tsagent`、`policies/` | 沙箱与容错、策略与审计、观测、microVM 代理、能力表 | 王浩 |
| `internal/ctxmgr`、`gateway`、`sdk/python`、`adapters/`、`scenarios/`、`bench/`、`web/` | 上下文管理、模型网关、SDK、框架适配、场景、实验、观测面板 | 安南 |
| `bpf/` | eBPF 程序（调度、观测、LSM） | 刘金河、王浩 |
| `tools/` | 模拟模型服务、故障注入 | 安南、王浩 |
| `scripts/`、`configs/`、`docs/` | 体检与部署脚本、配置、文档 | 公共 |

参与开发请先读 [CONTRIBUTING.md](CONTRIBUTING.md)；用 AI 编码助手时它会先读 [AGENTS.md](AGENTS.md)。

## 团队

三人行必有死锁：安南、刘金河、王浩。指导教师：陈鹏飞。

## 许可证

[木兰宽松许可证，第 2 版（MulanPSL-2.0）](LICENSE)
