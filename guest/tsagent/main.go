// tsagent 是跑在 microVM 里的小代理：经 vsock 接收 tianshud 的工具调用，
// 在虚拟机里执行并返回结果（规划书第 5 章）。
//
// 负责人：王浩。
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
	if err := initSystem(); err != nil { // 作 microVM 的 PID 1 时先挂文件系统
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	if err := serve(version.Version); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
}
