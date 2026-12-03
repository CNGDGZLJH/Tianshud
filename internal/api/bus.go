// bus.go 是通信总线的 HTTP 处理函数（规划书第 7 章、表 2.1 的 /v1/bus/* 与 /v1/board/*）。
// 总线本体在 internal/bus；这里只做请求解码、鉴权后的转发与错误码映射。
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"strings"
	"tianshu/internal/bus"
	"tianshu/internal/ctxmgr"
)

// 运维客户端可管理纯文本信箱；Agent 请求须绑定到自己的 cgroup。
func (s *Server) busIdentity(w http.ResponseWriter, r *http.Request, id string) bool {
	p, ok := r.Context().Value(peerKey{}).(peer)
	if ok && p.uid == 0 && r.Header.Get("X-Agent-Id") == "" && !strings.Contains(p.group, "/tianshu/") {
		return true
	}
	if s.ST == nil {
		writeErr(w, http.StatusForbidden, "缺少身份记录")
		return false
	}
	if a, status, reason := s.callerAgent(r, id); a == nil {
		writeErr(w, status, reason)
		return false
	}
	return true
}
func (s *Server) canSend(w http.ResponseWriter, r *http.Request, m bus.Message) bool {
	if !s.busIdentity(w, r, m.From) {
		return false
	}
	if len(m.Refs) == 0 {
		return true
	}
	if s.LLM == nil || s.LLM.Ctx == nil {
		notImplemented(w, r)
		return false
	}
	for _, id := range m.Refs {
		seg, ok := s.LLM.Ctx.Get(id)
		if !ok || !s.LLM.Ctx.InView(m.From, id) || seg.Kind == ctxmgr.History {
			writeErr(w, http.StatusForbidden, "发送者不能共享该上下文段")
			return false
		}
	}
	return true
}

// busSend 点对点发消息（POST /v1/bus/send）。对方信箱满 → 429（背压）。
func (s *Server) busSend(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	var m bus.Message
	if err := decode(w, r, &m); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.canSend(w, r, m) {
		return
	}
	if err := s.Bus.Send(r.Context(), m); err != nil {
		if errors.Is(err, bus.ErrBusy) {
			writeErr(w, http.StatusTooManyRequests, "对方信箱已满")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// busPublish 发布到主题（POST /v1/bus/publish）。
func (s *Server) busPublish(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	var m bus.Message
	if err := decode(w, r, &m); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.canSend(w, r, m) {
		return
	}
	if err := s.Bus.Publish(r.Context(), m); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// busRecv 长轮询收消息（GET /v1/bus/recv?agent=&timeout_s=）。
// 阻塞到消息到达或超时；超时返回 408。Agent 阻塞期间由总线回调置 WAITING。
func (s *Server) busRecv(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	agent := r.URL.Query().Get("agent")
	if agent == "" {
		writeErr(w, http.StatusBadRequest, "recv 需要 agent 参数")
		return
	}
	if !s.busIdentity(w, r, agent) {
		return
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
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	m, err := s.Bus.Recv(ctx, agent)
	if err != nil {
		writeErr(w, http.StatusRequestTimeout, "等待消息超时或取消")
		return
	}
	if len(m.Refs) > 0 && s.LLM != nil && s.LLM.Ctx != nil {
		s.LLM.Ctx.Grant(agent, m.Refs)
	}
	writeJSON(w, http.StatusOK, m)
}

// busSubscribe 订阅主题（POST /v1/bus/subscribe，表 2.1 之外的附加接口）。
func (s *Server) busSubscribe(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	var req struct {
		Agent string `json:"agent"`
		Topic string `json:"topic"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Agent == "" || req.Topic == "" {
		writeErr(w, http.StatusBadRequest, "subscribe 需要 agent 与 topic")
		return
	}
	if !s.busIdentity(w, r, req.Agent) {
		return
	}
	if err := s.Bus.Subscribe(req.Agent, req.Topic); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// boardGet 读黑板（GET /v1/board/{key}）。键不存在 → 404。
func (s *Server) boardGet(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	e, err := s.Bus.BoardGet(r.PathValue("key"))
	if err != nil {
		if errors.Is(err, bus.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "黑板键不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// boardPut 黑板 CAS 写（PUT /v1/board/{key}）。版本不匹配 → 409 并带当前版本。
func (s *Server) boardPut(w http.ResponseWriter, r *http.Request) {
	if s.Bus == nil {
		notImplemented(w, r)
		return
	}
	var req struct {
		Version int64           `json:"version"`
		Value   json.RawMessage `json:"value"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	nv, err := s.Bus.BoardCAS(r.PathValue("key"), req.Version, req.Value)
	if err != nil {
		if errors.Is(err, bus.ErrVersion) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "版本号不匹配", "version": nv})
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": nv})
}
