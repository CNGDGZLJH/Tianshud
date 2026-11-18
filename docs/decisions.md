# 决策记录

重要的技术决定记在这里：日期、决定、理由、谁定的。改决定时不删旧条目，加一条新的。

## 2026-11-18 仓库与工程基建（安南）

- **托管**：官方分配的 eduxiji GitLab 项目，不另开 GitHub/Gitee。项目可见性暂时保持现状；规划书 PDF 不进仓库（写在 `.gitignore`）。
- **许可证**：木兰宽松许可证第 2 版（MulanPSL-2.0），和“基于国产开源操作系统”的定位一致。
- **Go 模块名**：`tianshu`；`go.mod` 写 `go 1.22`（规划书定的最低版本），开发机可以用更新的 Go。
- **依赖**：Go 只用 `gopkg.in/yaml.v3`；Python SDK 只用标准库；开发依赖锁版本，见 `requirements-dev.txt`。
- **socket 路径**：正式部署 `/run/tianshu/tianshud.sock`；开发配置用仓库下的 `run/tianshud.sock`，不需要 root；环境变量 `TIANSHU_SOCK` 优先。
- **分支缩写**：安南 `an/`、刘金河 `ljh/`、王浩 `wh/`。
- **CI**：项目没有可用的 Runner，先用本地 `pre-push` 钩子跑 `make check`；`.gitlab-ci.yml` 已写好，注册 Runner 后启用。
- **骨架和规划书的出入**：
  - `ctxmgr.Kind` 比代码 6.1 多一个 `Role`（角色说明），排在 `Shared` 之后，落实 6.4 节“把角色说明从系统提示里拆出来”；`Segment` 用 `Content` 字段放正文（持久化以后冷的段只留在 `blobs/`）。
  - 新增 `GET /v1/health`，给 `tsctl health` 和部署脚本检查用。
  - Python SDK 的 `Agent.llm` 现在直接收 OpenAI 格式的 messages，上下文视图做好以后再改成收视图。

## 待定

- [ ] 内核路线（一、二、三）：刘金河，11 月 20 日前定（规划书 2.3 节）
- [ ] SQLite 驱动：刘金河
- [ ] 场景一的任务格式：安南
