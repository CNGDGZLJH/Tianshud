package api

import (
	"net/http"

	"tianshu/internal/ctxmgr"
)

// 上下文段和视图的接口（表 2.1，负责人安南）：第 1 周的最小实现，段和视图只放内存（ctxmgr），
// 视图只支持 map；unmap、compress 按 6.9 节的步骤补上。都只能由 Agent 自己调用。

var segKinds = map[string]ctxmgr.Kind{
	"system": ctxmgr.System, "shared": ctxmgr.Shared, "task": ctxmgr.Task,
	"history": ctxmgr.History, "tool": ctxmgr.ToolOut, "summary": ctxmgr.Summary,
}

var kindNames = map[ctxmgr.Kind]string{
	ctxmgr.System: "system", ctxmgr.Shared: "shared", ctxmgr.Task: "task",
	ctxmgr.History: "history", ctxmgr.ToolOut: "tool", ctxmgr.Summary: "summary",
}

// ctxAgent 取调用方 Agent 的 ID（X-Agent-Id，并核对 cgroup）；失败时已写好错误响应。
func (s *Server) ctxAgent(w http.ResponseWriter, r *http.Request, id string) bool {
	if s.LLM == nil || s.LLM.Ctx == nil || s.ST == nil {
		notImplemented(w, r)
		return false
	}
	if a, status, reason := s.callerAgent(r, id); a == nil {
		writeErr(w, status, reason)
		return false
	}
	return true
}

// createSegment：POST /v1/ctx/segments，{"role", "content", "kind"} → {"id", "tokens"}。
// kind 不写时 role 为 system 的算 system 段，其余算 history 段。
func (s *Server) createSegment(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Agent-Id")
	if !s.ctxAgent(w, r, id) {
		return
	}
	var req struct {
		Role    string `json:"role"`
		Content string `json:"content"`
		Kind    string `json:"kind"`
	}
	if err := decode(w, r, &req); err != nil || req.Role == "" {
		writeErr(w, http.StatusBadRequest, "新建段需要 role 和 content")
		return
	}
	if req.Kind == "" {
		req.Kind = "history"
		if req.Role == "system" {
			req.Kind = "system"
		}
	}
	kind, ok := segKinds[req.Kind]
	if !ok {
		writeErr(w, http.StatusBadRequest, "kind 只能是 system、shared、task、history、tool、summary")
		return
	}
	owner := id
	if kind == ctxmgr.System || kind == ctxmgr.Shared {
		owner = "" // 共享段没有所有者（代码 6.1）
	}
	seg := s.LLM.Ctx.Put(kind, req.Role, owner, req.Content)
	got, _ := s.LLM.Ctx.Get(seg)
	writeJSON(w, http.StatusCreated, map[string]any{"id": seg, "tokens": got.Tokens})
}

// getSegment：GET /v1/ctx/segments/{id}，只能读自己视图里有的段（6.7 节），否则 403。
func (s *Server) getSegment(w http.ResponseWriter, r *http.Request) {
	agent := r.Header.Get("X-Agent-Id")
	if !s.ctxAgent(w, r, agent) {
		return
	}
	id := r.PathValue("id")
	if !s.LLM.Ctx.InView(agent, id) {
		writeErr(w, http.StatusForbidden, "这个段不在调用方的上下文视图里")
		return
	}
	seg, ok := s.LLM.Ctx.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "段不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": seg.ID, "kind": kindNames[seg.Kind], "role": seg.Role(),
		"content": seg.Blob, "tokens": seg.Tokens, "taint": seg.Taint})
}

// modifyView：POST /v1/agents/{id}/ctx，{"op": "map", "refs": [段 ID…]} → {"version", "refs"}。
func (s *Server) modifyView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.ctxAgent(w, r, id) {
		return
	}
	var req struct {
		Op   string   `json:"op"`
		Refs []string `json:"refs"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Op != "map" {
		writeJSON(w, http.StatusNotImplemented, Error{Error: "视图操作现在只支持 map", Path: r.Method + " " + r.URL.Path})
		return
	}
	v, err := s.LLM.Ctx.AppendTo(id, req.Refs...)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v.Version, "refs": v.Refs})
}
