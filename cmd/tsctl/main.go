// tsctl 是天枢的命令行工具。
//
// 负责人：刘金河（chaos 子命令归王浩，ctx 子命令归安南）。
// 用法：tsctl [-sock 路径] <子命令> [参数]
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"tianshu/internal/config"
)

const usage = `用法：tsctl [-sock 路径] <子命令>

子命令：
  health                检查 tianshud 是否在运行
  ps                    列出全部 Agent（未实现）
  kill|suspend|resume ID  控制一个 Agent（未实现）
  ctx ID                列出 Agent 的上下文视图（未实现，安南）
  chaos kill|oom ID     故障注入（未实现，王浩）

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
	case "health":
		if err := health(path); err != nil {
			fmt.Fprintln(os.Stderr, "tsctl:", err)
			os.Exit(1)
		}
	case "ps", "kill", "suspend", "resume", "ctx", "chaos":
		fmt.Fprintf(os.Stderr, "tsctl: %s 还没有实现\n", flag.Arg(0))
		os.Exit(3)
	default:
		flag.Usage()
		os.Exit(2)
	}
}

// health 请求 GET /v1/health 并打印结果。
func health(sock string) error {
	c := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}},
	}
	resp, err := c.Get("http://tianshud/v1/health")
	if err != nil {
		return fmt.Errorf("连不上 %s: %w", sock, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读回复: %w", err)
	}
	fmt.Print(string(b))
	return nil
}
