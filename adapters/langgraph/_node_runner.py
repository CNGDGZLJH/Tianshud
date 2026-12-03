"""agent_node 派生的子 Agent 进程从这里启动：先按父进程的 sys.path 设好导入路径，再执行节点函数。

argv：<父进程的 sys.path，用 os.pathsep 连起来> <节点函数所在文件> <函数的 qualname> <黑板键前缀>
tianshud 启动 Agent 程序时不带父进程的环境变量，所以导入路径从命令行传。
"""

import os
import sys


def main() -> None:
    paths, path, qualname, key = sys.argv[1:5]
    for p in reversed(paths.split(os.pathsep)):
        if p not in sys.path:
            sys.path.insert(0, p)
    here = os.path.dirname(os.path.abspath(__file__))
    if here not in sys.path:
        sys.path.insert(0, here)
    import tianshu_langgraph

    tianshu_langgraph.child_main(path, qualname, key)


if __name__ == "__main__":
    main()
