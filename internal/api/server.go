// Package api 是 tianshud 的 HTTP 接口（规划书表 2.1）：Unix socket 上的 HTTP 加 JSON，
// 事件流用 SSE。
//
// 负责人：刘金河。
// 状态：待冻结（11 月 20 日冻结，之后只加接口、加字段，不改名、不删）。
// 已接入 Agent 生命周期、任务子集、通信总线、工具调用、模型调用和实时事件。
// 模块未装配时，相应路由返回 501。
//
// 路由表 Routes / 错误类型 Error 见 types.go（附录 A 约定，冻结后只加不改）。
//
// 鉴权（2.5 / 3.2）：SO_PEERCRED 取调用方 uid/pid。uid==0（root，tsctl 或运维）
// 放行；否则读 /proc/<pid>/cgroup，调用进程必须位于 /tianshu/ 子树（即它本身是
// 某个 Agent）。第 2 周按 X-Agent-Id 细化到“只能动自己的 mailbox/board”。
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/bus"
	"tianshu/internal/lifecycle"
	"tianshu/internal/obs"
	"tianshu/internal/sched"
	"tianshu/internal/store"
)

// Server 是 HTTP 接口，汇集要暴露的后端（构造后只读）。
type Server struct {
	mux    *http.ServeMux
	LC     *lifecycle.Manager
	SC     *sched.Sched
	ST     *store.Store
	Bus    bus.Bus
	Tools  *ToolService
	LLM    *LLMService
	Events *obs.Hub
}

// NewServer 注册全部路由（桩模式：依赖为 nil，所有业务接口返回 501）。
// 保留无参构造以兼容骨架测试；真实守护进程用 NewServerWithDeps。
func NewServer() *Server { return NewServerWithDeps(nil, nil, nil, nil) }

// NewServerWithDeps 接上真实后端：表 2.1 中已实现的接上处理函数，
// 其余仍返回 501。骨架约定“各模块做好以后在这里加依赖并替换处理函数”。
// 某个依赖为 nil 时，对应接口退回 501（便于分模块逐步接入）。
func NewServerWithDeps(lc *lifecycle.Manager, sc *sched.Sched, st *store.Store, b bus.Bus) *Server {
	s := &Server{mux: http.NewServeMux(), LC: lc, SC: sc, ST: st, Bus: b}
	impl := map[string]http.HandlerFunc{
		"POST /v1/agents":             s.createAgent,
		"GET /v1/agents/{id}":         s.getAgent,
		"POST /v1/agents/{id}/tool":   s.runTool,
		"POST /v1/agents/{id}/llm":    s.callLLM,
		"POST /v1/ctx/segments":       s.createSegment,
		"GET /v1/ctx/segments/{id}":   s.getSegment,
		"POST /v1/agents/{id}/ctx":    s.modifyView,
		"GET /v1/events":              s.streamEvents,
		"POST /v1/agents/{id}/signal": s.signalAgent,
		"GET /v1/agents/{id}/wait":    s.waitAgent,
		"POST /v1/tasks":              s.createTask,
		"GET /v1/tasks/{id}":          s.getTask,
		"POST /v1/bus/send":           s.busSend,
		"POST /v1/bus/publish":        s.busPublish,
		"GET /v1/bus/recv":            s.busRecv,
		"GET /v1/board/{key}":         s.boardGet,
		"PUT /v1/board/{key}":         s.boardPut,
	}
	for _, r := range Routes {
		key := r.Method + " " + r.Path
		if h, ok := impl[key]; ok {
			s.mux.HandleFunc(key, h)
		} else {
			s.mux.HandleFunc(key, notImplemented)
		}
	}
	// 表 2.1 之外的附加接口（冻结后“只加接口”允许）：列表 / 迁移审计 / 任务完成回填 / 订阅 / 查看上下文视图。
	s.mux.HandleFunc("GET /v1/agents", s.listAgents)
	s.mux.HandleFunc("GET /v1/agents/{id}/transitions", s.transitionsAgent)
	s.mux.HandleFunc("GET /v1/tasks", s.listTasks)
	s.mux.HandleFunc("POST /v1/tasks/{id}/complete", s.completeTask)
	s.mux.HandleFunc("POST /v1/bus/subscribe", s.busSubscribe)
	s.mux.HandleFunc("GET /v1/agents/{id}/ctx", s.getView)
	return s
}

// Handler 返回带鉴权中间件的处理器（测试与 Serve 都用它）。
func (s *Server) Handler() http.Handler { return s.auth(s.track(s.mux)) }

// track 把每个来自 Agent 进程的请求报给生命周期，供无进展挂死检测用
// （请求进行中不算挂死，开始和结束算一次进展）。
func (s *Server) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := r.Context().Value(peerKey{}).(peer); ok && p.group != "" && s.LC != nil {
			defer s.LC.BeginRequest(p.group)()
		}
		next.ServeHTTP(w, r)
	})
}

// ServeHTTP 实现 http.Handler。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Handler().ServeHTTP(w, r)
}

func notImplemented(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, Error{Error: "未实现", Path: r.Method + " " + r.URL.Path})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // 客户端断开时写失败，没有别的可做
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, Error{Error: msg})
}

// decode 限制 1MB 请求体。
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	defer func() { _ = r.Body.Close() }()
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v)
}

// ---- 鉴权 ----

type peer struct {
	uid   uint32
	pid   int32
	group string // 接受连接时从内核取得的 cgroup v2 路径
}

type peerKey struct{}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := r.Context().Value(peerKey{}).(peer)
		if p.uid == 0 {
			next.ServeHTTP(w, r)
			return
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", p.pid))
		if err == nil && strings.Contains(string(data), "/tianshu/") {
			next.ServeHTTP(w, r)
			return
		}
		writeErr(w, http.StatusForbidden, "caller is neither root nor a tianshu agent process")
	})
}

// ---- agents ----

type createAgentReq struct {
	Role         string    `json:"role"`
	Parent       string    `json:"parent,omitempty"`
	Policy       string    `json:"policy,omitempty"`
	Quota        acb.Quota `json:"quota,omitempty"`
	SandboxLevel int       `json:"sandbox_level,omitempty"`
	Cmd          []string  `json:"cmd"`                   // tsctl / 第 1 周客户端用 cmd
	Program      []string  `json:"program"`               // 表 2.1 SpawnSpec 用 program；两者兼容
	InheritCtx   *bool     `json:"inherit_ctx,omitempty"` // 有 parent 时默认 true：子 Agent 按引用继承父的上下文视图（6.3 节）
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	if s.LC == nil {
		notImplemented(w, r)
		return
	}
	var req createAgentReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	argv := req.Cmd
	if len(argv) == 0 {
		argv = req.Program
	}
	if len(argv) == 0 {
		writeErr(w, http.StatusBadRequest, "cmd/program is required (week 1: L0/L1 local process)")
		return
	}
	a, err := s.LC.Spawn(lifecycle.SpawnRequest{
		Role: req.Role, Parent: req.Parent, Policy: req.Policy,
		Quota: req.Quota, SandboxLevel: req.SandboxLevel, Cmd: argv,
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if req.Parent != "" && (req.InheritCtx == nil || *req.InheritCtx) && s.LLM != nil && s.LLM.Ctx != nil {
		// 派生就是 fork：只复制父视图的引用，不复制正文（写时复制，负责人安南）
		if _, err := s.LLM.Ctx.ForkTo(req.Parent, a.ID); err != nil {
			writeErr(w, http.StatusInternalServerError, "继承上下文失败: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	if s.LC == nil {
		notImplemented(w, r)
		return
	}
	writeJSON(w, http.StatusOK, s.LC.List())
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	if s.LC == nil {
		notImplemented(w, r)
		return
	}
	a, err := s.LC.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

type signalReq struct {
	Signal string `json:"signal"` // suspend | resume | kill
}

func (s *Server) signalAgent(w http.ResponseWriter, r *http.Request) {
	if s.LC == nil {
		notImplemented(w, r)
		return
	}
	var req signalReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	var err error
	switch req.Signal {
	case "suspend":
		err = s.LC.Suspend(id)
	case "resume":
		err = s.LC.Resume(id)
	case "kill":
		err = s.LC.Kill(id, "killed")
	default:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown signal %q (want suspend|resume|kill)", req.Signal))
		return
	}
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeErr(w, status, err.Error())
		return
	}
	a, _ := s.LC.Get(id)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) waitAgent(w http.ResponseWriter, r *http.Request) {
	if s.LC == nil {
		notImplemented(w, r)
		return
	}
	id := r.PathValue("id")
	var target *acb.State
	if qs := r.URL.Query().Get("state"); qs != "" {
		st := acb.State(strings.ToUpper(qs))
		target = &st
	} else {
		st := acb.Exited
		target = &st
	}
	timeout := 30 * time.Second
	if ts := r.URL.Query().Get("timeout_s"); ts != "" {
		d, err := time.ParseDuration(ts + "s")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		timeout = d
	}
	a, err := s.LC.Wait(id, target, timeout)
	if err == lifecycle.ErrTimeout {
		writeErr(w, http.StatusRequestTimeout, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) transitionsAgent(w http.ResponseWriter, r *http.Request) {
	if s.ST == nil {
		notImplemented(w, r)
		return
	}
	ts, err := s.ST.Transitions(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

// ---- tasks ----

type createTaskReq struct {
	TimeoutS int             `json:"timeout_s,omitempty"`
	ID       string          `json:"id,omitempty"`
	Role     string          `json:"role"`
	Parent   string          `json:"parent,omitempty"`
	Deps     []string        `json:"deps,omitempty"`
	Prompt   string          `json:"prompt,omitempty"`
	Program  []string        `json:"program,omitempty"`
	Workdir  string          `json:"workdir,omitempty"`
	Est      float64         `json:"est,omitempty"`
	Demand   sched.Resources `json:"demand,omitempty"`
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	if s.SC == nil {
		notImplemented(w, r)
		return
	}
	var req createTaskReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.TimeoutS < 0 || req.TimeoutS > 2147483647 || req.Demand.Mem < 0 || req.Demand.Mem >= 1<<63 {
		writeErr(w, http.StatusBadRequest, "invalid task resource limit")
		return
	}
	if req.Program != nil || req.Workdir != "" {
		caller, ok := r.Context().Value(peerKey{}).(peer)
		if !ok || caller.uid != 0 {
			writeErr(w, http.StatusForbidden, "only the local operator may submit a host program")
			return
		}
		if len(req.Program) == 0 || req.Program[0] == "" || (req.Workdir != "" && !filepath.IsAbs(req.Workdir)) {
			writeErr(w, http.StatusBadRequest, "expected nonempty program argv and absolute workdir")
			return
		}
	}
	if req.ID == "" {
		n, err := s.ST.NextSeq("task")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		req.ID = fmt.Sprintf("t-%d", n)
	}
	t := &sched.Task{
		ID: req.ID, Role: req.Role, Parent: req.Parent,
		TimeoutS: req.TimeoutS, Program: req.Program, Workdir: req.Workdir, Deps: req.Deps, Prompt: req.Prompt, Est: req.Est, Demand: req.Demand,
	}
	if err := s.SC.Submit(t); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	got, _ := s.SC.Get(req.ID)
	writeJSON(w, http.StatusCreated, got)
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	if s.SC == nil {
		notImplemented(w, r)
		return
	}
	writeJSON(w, http.StatusOK, s.SC.List())
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	if s.SC == nil {
		notImplemented(w, r)
		return
	}
	t, err := s.SC.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

type completeTaskReq struct {
	ActualS float64 `json:"actual_s"`
	MemPeak int64   `json:"mem_peak,omitempty"`
}

func (s *Server) completeTask(w http.ResponseWriter, r *http.Request) {
	if s.SC == nil {
		notImplemented(w, r)
		return
	}
	var req completeTaskReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.SC.Complete(r.PathValue("id"),
		time.Duration(req.ActualS*float64(time.Second)), req.MemPeak); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	t, _ := s.SC.Get(r.PathValue("id"))
	writeJSON(w, http.StatusOK, t)
}

// ---- unix listener with SO_PEERCRED ----

type credConn struct {
	net.Conn
	p peer
}

type credListener struct{ l net.Listener }

// NewListener 在 path 上监听 unix socket，Accept 时抓取对端 SO_PEERCRED。
func NewListener(path string) (net.Listener, error) {
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return nil, err
	}
	// 陈旧 socket 文件会让 bind 失败；活跃监听者由调用方先行探测。
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	return &credListener{l: l}, nil
}

func (cl *credListener) Accept() (net.Conn, error) {
	c, err := cl.l.Accept()
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return c, nil
	}
	var p peer
	if sc, err := uc.SyscallConn(); err == nil {
		_ = sc.Control(func(fd uintptr) {
			u, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			if err == nil && u != nil {
				p.uid, p.pid = u.Uid, u.Pid
				p.group = peerGroup(int(fd), u.Pid)
			}
		})
	}
	return &credConn{Conn: c, p: p}, nil
}

func (cl *credListener) Close() error   { return cl.l.Close() }
func (cl *credListener) Addr() net.Addr { return cl.l.Addr() }

// Serve 在 handler 外层注入 ConnContext，把 credConn 的对端凭据放进 ctx。
func Serve(l net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if cc, ok := c.(*credConn); ok {
				return context.WithValue(ctx, peerKey{}, cc.p)
			}
			return ctx
		},
	}
	// Serve 返回时关闭已接受的连接，避免重启后旧 keep-alive 请求仍访问旧状态。
	defer func() { _ = srv.Close() }()
	return srv.Serve(l)
}

func dirOf(path string) string {
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		return path[:i]
	}
	return "."
}
