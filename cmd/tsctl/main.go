// tsctl 是天枢的命令行工具（规划书第 3、5、6 章）。
//
// 负责人：刘金河（chaos 子命令归王浩，ctx 子命令归安南）。
// 用法：tsctl [-sock 路径] <子命令> [参数]
package main

import (
	"flag"
	"fmt"
	"os"

	"tianshu/internal/config"
)

const usage = `用法：tsctl [-sock 路径] <子命令>

子命令：
  ps                      列出全部 Agent 的状态
  kill|suspend|resume ID  控制一个 Agent
  ctx ID                  列出 Agent 视图里的段和引用计数
  chaos kill|oom ID       故障注入

socket 路径的优先级：-sock 参数 > 环境变量 TIANSHU_SOCK > ` + config.DefaultSocket + "\n"

func main() {
	sock := flag.String("sock", "", "tianshud 的 socket 路径")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	path := *sock
	if path == "" {
		path = os.Getenv("TIANSHU_SOCK")
	}
	if path == "" {
		path = config.DefaultSocket
	}

	switch flag.Arg(0) {
	case "ps", "kill", "suspend", "resume", "ctx", "chaos":
		fmt.Fprintf(os.Stderr, "tsctl: %s 还没有实现（socket %s）\n", flag.Arg(0), path)
		os.Exit(3)
	default:
		flag.Usage()
		os.Exit(2)
	}
}
