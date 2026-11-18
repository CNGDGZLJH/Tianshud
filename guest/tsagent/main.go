// tsagent 是跑在 microVM 里的小代理：经 vsock 接收 tianshud 的工具调用，
// 在虚拟机里执行并返回结果（规划书第 5 章）。
//
// 负责人：王浩。
// 骨架：现在只打印版本，负责人可以整体改写。
package main

import (
	"flag"
	"fmt"
	"os"

	"tianshu/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	fmt.Fprintln(os.Stderr, "tsagent: 还没有实现")
	os.Exit(3)
}
