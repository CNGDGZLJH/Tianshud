// Command e7noop 是 E7 的下限服务（bench/e7_noop.py --mode baseline 起它）。
//
// 它和 tianshud 用同一套 net/http、同样监听 Unix socket，对任何请求只回 "[]"，
// 不查身份、不读 ACB、不写审计。单独一个进程，不和测量的 Python 客户端抢 GIL。
// 同一个客户端测它和测真 tianshud，两者之差就是 tianshud 处理一次请求的开销。
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	sock := flag.String("sock", "", "监听的 Unix socket 路径")
	flag.Parse()
	if *sock == "" {
		fmt.Fprintln(os.Stderr, "e7noop: 需要 -sock")
		os.Exit(2)
	}
	_ = os.Remove(*sock)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e7noop:", err)
		os.Exit(1)
	}
	body := []byte("[]")
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "e7noop:", err)
		os.Exit(1)
	}
}
