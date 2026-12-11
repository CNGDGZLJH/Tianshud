"""B0 的工具：在宿主机上用 subprocess 直接执行，没有沙箱、没有审计（规划书 9.2 节）。

四个工具的参数和输出与天枢一致（场景一的 Agent 和剧本不用改）：
  read_file(path)        读工作目录里的文件
  list_dir(path=".")     列出直接子项，目录以 / 结尾
  grep(pattern, path=".") 在 .py 文件里按固定文本搜索，输出「路径:行号:内容」
  bash(cmd)              在工作目录里执行，返回标准输出
失败的语义也和天枢一样：命令跑完但退出码非零时（read_file 的文件不存在也算），输出和「[退出码 N]」照样
交回给模型（天枢 !51、12.10 的 analyze、12.11 的 read_file）；read_file 和天枢一样用 `head -c 1048576`
读，报错原文一字不差。执行器本身出错 500「工具执行失败」，超时 504，参数不对 400，不在角色的工具表里 403
（天枢由 policies/<角色>.yaml 判定）。

负责人：安南。
"""

from __future__ import annotations

import os
import subprocess
from pathlib import Path

TOOL_TIMEOUT_S = 120  # 和 scenarios/swe/tests/fake_tianshud.py 一致


class ToolError(Exception):
    def __init__(self, status: int, message: str):
        super().__init__(message)
        self.status = status
        self.message = message


def run_tool(workdir: str | Path, name: str, args: dict, allowed: list[str]) -> str:
    """在 workdir 里执行一个工具，返回输出；失败抛 ToolError。"""
    if name not in allowed:
        raise ToolError(403, f"工具 {name} 不在能力表里")
    root = Path(workdir).resolve()

    def inside(rel: str) -> Path:
        p = (root / rel).resolve()
        if p != root and root not in p.parents:
            raise ToolError(403, "路径不在仓库里")
        return p

    try:
        if name == "read_file":
            inside(args["path"])
            argv = ["head", "-c", "1048576", "--", args["path"]]
        elif name == "list_dir":
            d = inside(args.get("path", "."))
            return "\n".join(sorted(x.name + ("/" if x.is_dir() else "") for x in d.iterdir() if x.name != ".git"))
        if name in ("read_file", "grep", "bash"):
            if name == "grep":
                inside(args.get("path", "."))
                argv = ["grep", "-rn", "-F", "--include=*.py", args["pattern"], args.get("path", ".")]
            elif name == "bash":
                argv = ["bash", "-c", args["cmd"]]
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            if name == "read_file":
                env["LC_ALL"] = "C.UTF-8"  # 报错用英文原文，和天枢沙箱里一样
            r = subprocess.run(argv, cwd=root, env=env, capture_output=True, encoding="utf-8", errors="replace",
                               timeout=TOOL_TIMEOUT_S)
            if name == "grep" and r.returncode == 1:
                return r.stdout  # 没有匹配不算失败（和天枢的工作区执行器一样）
            if r.returncode != 0:
                # 和天枢一样（!51、12.10 的 analyze）：命令跑完但退出码非零时输出照样交回，附上退出码
                return r.stdout + r.stderr + f"\n[退出码 {r.returncode}]\n"
            return r.stdout
    except (KeyError, TypeError) as e:
        raise ToolError(400, f"工具参数无效：{e}") from e
    except OSError as e:
        raise ToolError(500, f"工具执行失败：{e}") from e
    except subprocess.TimeoutExpired as e:
        raise ToolError(504, "工具执行超时") from e
    raise ToolError(403, f"工具 {name} 不在能力表里")
