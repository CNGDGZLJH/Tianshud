# 2026-11-29 git 钩子里跑的测试会写坏外面的仓库

**现象**：推送 `an/swe-scenario` 时，pre-push 钩子跑 `make check`。跑完以后，共用仓库 `.git/config` 里的 `core.bare` 变成了 `true`，主工作目录的 git 命令全部失效；本地分支上多了 7 个「快照」提交（没有被推上去）。

**原因**：git 运行钩子时会设置 `GIT_DIR`（worktree 里指向 `.git/worktrees/<名字>`）等环境变量。场景一的 `run.py` 会在临时目录里 `git init`、`git add`、`git commit`，给库做快照，测试里会调用它。子进程继承了 `GIT_DIR`，结果 `git init` 改了共用配置，`git commit` 提交到了外面这个分支上。直接运行 `make check` 不会出这个问题，只有在钩子里跑时才会。

**处理**：`git config --file .git/config core.bare false`；在 worktree 里 `git reset --hard` 退回推送前的提交。

**以后**：脚本要在临时目录里用 git 时，先去掉环境里的 `GIT_*`（`scenarios/swe/validate.py` 的 `git_env()`），再加一个设了 `GIT_DIR` 的测试（`test_git_env_ignores_hook_variables`）。别的子进程（例如 Agent 程序、工具）也不要把 `GIT_*` 传下去。
