# 协作规范

三个人、一个月、一个仓库。规矩不多，但每条都要守，否则最后拼不起来。

## 一、第一次上手

```bash
git clone https://gitlab.eduxiji.net/T2026105589913088/project3328599-425389.git tianshu
cd tianshu
# 配好自己的提交身份和签名（见第四节），然后：
make setup    # 建 .venv、装开发依赖、装 git 钩子、检查签名配置
make check    # 应当全部通过
```

需要的工具：

- **Go 1.22 以上**。没有 root 也能装在自己目录下：从 <https://golang.google.cn/dl/> 下载 `go<版本>.linux-amd64.tar.gz`，解压到 `~/.local`，再把 `~/.local/go/bin` 加进 `PATH`；国内下模块设置 `export GOPROXY=https://goproxy.cn,direct`。
- **Python 3.11 以上**。`make setup` 会建 `.venv`，默认从清华镜像装依赖。
- 可选：`golangci-lint`（`go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest`），装了以后 `make check` 会顺带跑。

## 二、目录归属

每个目录都有负责人（`.gitlab/CODEOWNERS`、README 的目录表）。**谁的目录谁说了算**：要改别人的目录，在 MR 里请他审。骨架阶段放进去的接口和桩只是占位，负责人可以整体改写。

以下文件是三个人共同的约定，改动要**三个人都同意**：

- `internal/api/`、`docs/api.md`：HTTP 接口（11 月 20 日冻结，之后只加不改）
- `internal/acb/`：ACB 字段和状态机（同上）
- `bench/collect.py` 里的 CSV 列名
- `Makefile` 的目标名、`AGENTS.md`、本文件

## 三、分支与合并

- `main` 受保护：不能强推、不能删除。**不要直接往 `main` 推功能代码**。
- 每个功能一个分支，命名 `缩写/功能`：安南 `an/`、刘金河 `ljh/`、王浩 `wh/`，例如 `ljh/cgroup`、`an/gateway-ratelimit`。
- 开 MR 合并到 `main`，按模板填写：做了什么、怎么验证的、谁审的。
- **合并条件**：`make check` 通过；另一个人看过，在 MR 里留言「已审」（看不完的部分可以先让 LLM 按 AGENTS.md 的审查提示词初审）。
- MR 尽量小，一个 MR 只做一件事。合并方式用 merge commit，保留每个人的签名提交。
- 开始干活前 `git pull --rebase` 同步 `main`，减少冲突。

> 我们三个人共用一个 GitLab 账号，GitLab 分不出是谁推的，也没法在系统里强制「别人审过才能合」。所以靠**提交作者和签名**区分谁写的、靠 MR 里的「已审」留言记录谁审的，大家自觉遵守。

## 四、提交身份与签名

仓库要求**所有提交都签名**。每人用自己的名字和自己的 GPG 密钥，**只在这个仓库里**设置：

```bash
# 1. 生成密钥（没有就生成一把；邮箱可以用自己的，也可以用队伍的验证邮箱）
gpg --quick-gen-key "你的名字 <你的邮箱>" ed25519 sign 0
gpg --list-secret-keys --keyid-format long      # 记下指纹
gpg --armor --export <指纹>                      # 公钥

# 2. 把公钥加到 GitLab：https://gitlab.eduxiji.net/-/user_settings/gpg_keys
#    注意：GitLab 只把「密钥邮箱是账号已验证邮箱」的签名显示为「已验证」。

# 3. 在仓库里配置（不加 --global）
git config user.name  "你的名字"
git config user.email "你的邮箱"
git config user.signingkey <指纹>
git config commit.gpgsign true
git config tag.gpgsign true
```

提交信息用中文，第一行写清楚做了什么，前面加模块名，例如 `gateway: 按后端令牌桶限流`、`docs: 补充内核路线决策`。

## 五、每天和每周

- 每晚 10 点在群里各发三行：今天做完了什么、明天做什么、卡在哪。卡住超过半天就喊人。
- 周日晚 30 分钟线上会，对照里程碑（规划书第 10 章、`docs/checklists.md`）打勾。
- 踩过的坑写进 `docs/notes/`，答辩时「遇到的困难」一页就从这里来。

## 六、用 LLM 写代码

照规划书附录 A：接口和验收标准由人定，实现可以交给 LLM，但**合并前必须有人看懂**。让 LLM 干活时先让它读 `AGENTS.md`；先写测试再写实现；报错原文贴回去，不要转述。

## 七、CI

现在这个 GitLab 项目没有可用的 Runner，流水线是关着的，先靠本地的 `pre-push` 钩子（`make check`）把关。`.gitlab-ci.yml` 已经写好，等在 3090 或实验室物理机上注册了项目 Runner 就能启用。
