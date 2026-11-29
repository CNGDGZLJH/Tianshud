"""scenarios/swe/validate.py：校验场景一的修 bug 任务（规划书 9.1.1、9.7 节）。

每个任务必须满足：
  1. task.json 字段齐全，repo 指向 repos/ 下存在的库；
  2. 在干净的库上，隐藏测试全部通过（“改回去测试就过”）；
  3. 打上 bug.diff 以后，隐藏测试失败（“不改就不过”）。

用法：python3 scenarios/swe/validate.py              校验全部任务
      python3 scenarios/swe/validate.py example-001  只校验一个
负责人：安南。
"""

import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
REQUIRED = {"id", "repo", "issue", "bug_type", "hidden_test", "timeout_s"}
BUG_TYPES = {"边界条件", "比较符号", "默认参数", "异常处理", "类型转换", "其他"}


def git_env() -> dict:
    """调用 git 用的环境变量：去掉继承来的 GIT_*。

    在 git 钩子里（例如 pre-push 跑 make check）git 会设置 GIT_DIR 等变量，子进程里的
    git init、git commit 会继承它们，写进外面这个仓库（2026-11-29 踩过：把仓库改成了 bare，
    还在分支上多了提交）。我们在临时目录里用 git，一律不要这些变量。
    """
    return {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}


def run_hidden_test(repo_dir: Path, test_file: Path, timeout: int) -> bool:
    """在 repo_dir 里跑隐藏测试，返回是否全部通过。"""
    r = subprocess.run(
        [sys.executable, "-m", "pytest", "-q", "-p", "no:cacheprovider", str(test_file)],
        cwd=repo_dir,
        env={"PYTHONPATH": str(repo_dir), "PATH": "/usr/bin:/bin"},
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    return r.returncode == 0


def check_task(task_dir: Path) -> list[str]:
    """校验一个任务，返回问题列表（空列表表示合格）。"""
    problems = []
    try:
        task = json.loads((task_dir / "task.json").read_text(encoding="utf-8"))
    except (OSError, ValueError) as e:
        return [f"读不了 task.json：{e}"]
    missing = REQUIRED - task.keys()
    if missing:
        return [f"task.json 缺少字段：{sorted(missing)}"]
    if task["id"] != task_dir.name:
        problems.append(f"id {task['id']!r} 和目录名 {task_dir.name!r} 不一致")
    if task["bug_type"] not in BUG_TYPES:
        problems.append(f"bug_type 应为 {sorted(BUG_TYPES)} 之一")
    repo = HERE / "repos" / task["repo"]
    test_file = task_dir / task["hidden_test"]
    diff = task_dir / "bug.diff"
    for p in (repo, test_file, diff):
        if not p.exists():
            problems.append(f"不存在：{p.relative_to(HERE)}")
    if problems:
        return problems

    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp) / "repo"
        shutil.copytree(repo, work)
        test_copy = Path(tmp) / "hidden_test.py"  # 隐藏测试放在库外，Agent 看不到
        shutil.copy(test_file, test_copy)
        if not run_hidden_test(work, test_copy, task["timeout_s"]):
            problems.append("干净的库上隐藏测试没有通过")
        # 用 git apply 而不是 patch：openEuler 默认没有装 patch，git 是仓库的必备工具
        r = subprocess.run(["git", "apply", "-p1", str(diff)], cwd=work, env=git_env(), capture_output=True, text=True)
        if r.returncode != 0:
            problems.append(f"bug.diff 打不上：{r.stdout.strip() or r.stderr.strip()}")
        elif run_hidden_test(work, test_copy, task["timeout_s"]):
            problems.append("打上 bug.diff 以后隐藏测试仍然通过，bug 没有被测到")
    return problems


def main(argv=None) -> int:
    names = (argv if argv is not None else sys.argv[1:]) or sorted(
        p.name for p in (HERE / "tasks").iterdir() if p.is_dir()
    )
    bad = 0
    for name in names:
        problems = check_task(HERE / "tasks" / name)
        print(f"[{'合格' if not problems else '不合格'}] {name}")
        for p in problems:
            print(f"    - {p}")
        bad += bool(problems)
    print(f"共 {len(names)} 个任务，不合格 {bad} 个")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
