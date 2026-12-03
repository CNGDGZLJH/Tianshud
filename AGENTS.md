# 天枢 TianShu：给 AI 编码助手的项目说明

`CLAUDE.md` 是指向本文件的链接。每次干活前先读完本文件。

## 这是什么

面向多智能体的操作系统级执行时。守护进程 `tianshud`（Go）运行在 openEuler 上，Agent 通过 Unix socket 上的 HTTP 接口请求模型调用、工具调用、通信；`tianshud` 把这些请求落到 cgroup v2、eBPF、KVM 上。设计主线：Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备。

## 硬性规矩

- 不要修改 `internal/api/types.go` 和 `docs/api.md` 里的接口；需要改就停下来问。ACB 字段（`internal/acb/`）同样不改。
- 所有 ACB 状态修改只能通过 `lifecycle.Transit`，不能直接写 `acb.State`。
- **只改任务涉及的目录**。目录负责人见 `.gitlab/CODEOWNERS`；要动别人的目录，先停下来说明。
- 新代码必须带测试；需要 root 的测试在 `os.Geteuid() != 0` 时 `t.Skip`。
- eBPF 代码只能使用 `docs/kernel-helpers.txt` 里列出的辅助函数（该内核版本实际可用的）。
- 不要引入新的第三方依赖；确实需要时先说明理由。现有 Go 依赖只有 `gopkg.in/yaml.v3`，Python SDK 只用标准库。
- 错误不能吞掉：Go 里用 `fmt.Errorf("做什么: %w", err)` 带上下文返回；Python 里不写 `except: pass`。
- 不要编造外部 API（Firecracker 的请求字段、sched_ext 的函数名、cgroup 文件名、vLLM 的指标名）：对着官方文档原文和本机实际文件核对，拿不准就问。
- 写最简单能通过测试的实现，不要过度设计。
- 密钥只放环境变量，不写进代码和配置文件。
- 注释和文档用中文。

## 目录

```
cmd/tianshud/ cmd/tsctl/   守护进程、命令行（刘金河）
internal/
  api/       HTTP 接口；types.go 是接口约定（刘金河，冻结）
  acb/       ACB 与状态机（刘金河，冻结）
  lifecycle/ 创建、挂起、恢复、监督树（刘金河）
  sched/     DAG 调度、准入、Enforcer（刘金河）
  cgroup/    cgroup v2 封装（刘金河）
  bus/       信箱、发布订阅、黑板（刘金河）
  store/     SQLite 封装（刘金河）
  config/    配置文件（刘金河）
  sandbox/   进程级沙箱、Firecracker（王浩）
  policy/    能力表、审计（王浩）
  obs/       事件、eBPF 观测加载（王浩）
  ctxmgr/    上下文段、视图、压缩（安南）
  gateway/   模型网关（安南）
bpf/         eBPF 程序
guest/tsagent/  microVM 里的小代理（王浩）
sdk/python/tianshu/  Python SDK（安南）
adapters/    LangGraph、AutoGen 适配（安南）
scenarios/   三个应用场景（安南）
bench/       实验脚本与出图（安南）
tools/       模拟模型服务、故障注入
policies/    各角色的能力表 YAML（王浩）
configs/     配置；dev.yaml 是开发配置
scripts/     体检、开发环境、git 钩子、部署
web/         观测面板（安南）
docs/        接口文档、设计文档、环境记录、决策记录、踩坑记录
```

## 常用命令

```bash
make build    # 编译到 bin/
make test     # 不需要 root 的单元测试（go test + pytest）
make check    # 格式、静态检查、测试；推送前必须通过
make fmt      # 自动格式化
make run      # 起模拟模型服务和 tianshud（configs/dev.yaml）
make itest    # 需要 root 的集成测试
make bench    # 跑实验
```

开发和测试一律用模拟模型服务（`tools/mock_llm.py`），不要调真模型。

## 测试平台

- 比赛要求基于国产开源 OS 开发，本项目的平台是 openEuler 24.03 LTS SP3。**判定“通过”以 openEuler 上的结果为准**：验收、`make itest`、场景端到端、`make bench`、从零复现都必须在 openEuler 上跑，记录里写明 openEuler 版本、内核版本和提交号。各人的 openEuler 环境见 `docs/env.md`。
- 开发机可以是 Ubuntu 等其他 Linux，用来写代码、跑 `make check` 做快速反馈；其他系统上通过，不能代替 openEuler 上的结果。汇报时写清在哪个系统上测的，只在其他系统上验证过的要注明「openEuler 待验证」。
- 多系统兼容是附加项：在 Ubuntu 24.04 上跑 `make check` 和冒烟测试，结果记进 `docs/compat.md` 的兼容性表。遇到系统差异，测试按环境开关跳过并写明原因，不为它改正式运行的代码路径；差异和处理办法记进兼容性表。
- 真正起 bubblewrap 的测试要设 `TIANSHU_TEST_BWRAP=1` 才跑，在 openEuler 上必须跑；Ubuntu 默认的 AppArmor 不允许普通用户这样做（#11）。

## 干完活以后

告诉人：改了哪些文件、怎么验证的（贴 `make check` 的结果，写明在哪个系统上跑的）、有哪些不确定的地方。
