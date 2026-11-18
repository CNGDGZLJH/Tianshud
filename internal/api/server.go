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

	"tianshu/internal/version"
)

// Route 是一条接口。
type Route struct {
	Method, Path, Doc string
}

// Routes 是表 2.1 的全部接口，docs/api.md 和测试都以它为准。
var Routes = []Route{
	{"POST", "/v1/agents", "创建 Agent：角色、程序、父 Agent、能力表、资源配额"},
	{"GET", "/v1/agents/{id}", "读 ACB"},
	{"POST", "/v1/agents/{id}/signal", "suspend、resume、kill"},
	{"GET", "/v1/agents/{id}/wait", "阻塞到 Agent 结束，返回退出状态"},
	{"POST", "/v1/agents/{id}/llm", "模型调用（“系统调用”）：给上下文视图和新消息，返回回复"},
	{"POST", "/v1/agents/{id}/tool", "工具调用（“系统调用”）：工具名和参数，返回结果句柄"},
	{"POST", "/v1/tasks", "提交任务或派生子任务，带依赖"},
	{"GET", "/v1/tasks/{id}", "任务状态"},
	{"POST", "/v1/ctx/segments", "新建上下文段，返回段 ID"},
	{"GET", "/v1/ctx/segments/{id}", "读段内容（有权限检查）"},
	{"POST", "/v1/agents/{id}/ctx", "修改 Agent 的上下文视图：映射、解除、压缩"},
	{"POST", "/v1/bus/send", "点对点消息"},
	{"POST", "/v1/bus/publish", "发布到主题"},
	{"GET", "/v1/bus/recv", "长轮询收消息"},
	{"PUT", "/v1/board/{key}", "黑板写，带版本号"},
	{"GET", "/v1/board/{key}", "黑板读"},
	{"GET", "/v1/events", "SSE 事件流：状态转换、工具调用、资源事件"},
}

// Server 是 HTTP 接口。各模块做好以后，在这里加上它们的依赖并替换处理函数。
type Server struct {
	mux *http.ServeMux
}

// NewServer 注册全部路由。
func NewServer() *Server {
	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /v1/health", s.health)
	for _, r := range Routes {
		s.mux.HandleFunc(r.Method+" "+r.Path, notImplemented)
	}
	return s
}

// ServeHTTP 实现 http.Handler。
//
// TODO（刘金河）：除 /v1/health 外，每个请求都要带 X-Agent-Id 头；用 SO_PEERCRED
// 拿到对端进程号，核对它确实在这个 Agent 的 cgroup 里（“陷入”检查，2.5 节）。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version.Version})
}

func notImplemented(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, Error{Error: "未实现", Path: r.Method + " " + r.URL.Path})
}

// Error 是统一的错误响应。
type Error struct {
	Error string `json:"error"`
	Path  string `json:"path,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // 客户端断开时写失败，没有别的可做
}
