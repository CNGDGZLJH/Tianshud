// Package api 是 tianshud 的 HTTP 接口（规划书表 2.1）：Unix socket 上的 HTTP 加 JSON，
// 事件流用 SSE。
//
// 负责人：刘金河。
// 状态：待冻结（11 月 20 日冻结，之后只加接口、加字段，不改名、不删）。
// 骨架：表 2.1 的每个路径都已注册，先返回 501；各模块做好以后把处理函数换掉。
package api

import (
	"encoding/json"
	"net/http"
)

// Server 是 HTTP 接口。各模块做好以后，在这里加上它们的依赖并替换处理函数。
type Server struct {
	mux *http.ServeMux
}

// NewServer 注册全部路由。
func NewServer() *Server {
	s := &Server{mux: http.NewServeMux()}
	for _, r := range Routes {
		s.mux.HandleFunc(r.Method+" "+r.Path, notImplemented)
	}
	return s
}

// ServeHTTP 实现 http.Handler。
//
// TODO（刘金河）：每个请求都要带 X-Agent-Id 头；用 SO_PEERCRED
// 拿到对端进程号，核对它确实在这个 Agent 的 cgroup 里（“陷入”检查，2.5 节）。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func notImplemented(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, Error{Error: "未实现", Path: r.Method + " " + r.URL.Path})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // 客户端断开时写失败，没有别的可做
}
