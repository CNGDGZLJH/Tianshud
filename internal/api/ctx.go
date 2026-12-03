package api

import (
	"net/http"

	"tianshu/internal/ctxmgr"
)

// 上下文段和视图的接口（表 2.1，负责人安南）。段和视图由 ctxmgr 管，守护进程里落盘在
// 数据目录的 ctx/ 下（6.9 节第 1、2 步）。视图支持 map、unmap；compress 等第 3 周的算法 6.1。
// 段和视图的修改都只能由 Agent 自己调用；查看视图（GET）运维客户端也能调（tsctl ctx）。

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
	s.LLM.Ctx.Grant(id, []string{seg})
	writeJSON(w, http.StatusCreated, map[string]any{"id": seg, "tokens": got.Tokens})
}

// getSegment：GET /v1/ctx/segments/{id}，只能读自己视图里有的段，或者视图里存根换出的完整段
// （6.7 节），否则 403。
func (s *Server) getSegment(w http.ResponseWriter, r *http.Request) {
	agent := r.Header.Get("X-Agent-Id")
	if !s.ctxAgent(w, r, agent) {
		return
	}
	id := r.PathValue("id")
	seg, ok := s.LLM.Ctx.Get(id)
	if !s.LLM.Ctx.MayRead(agent, id) {
		writeErr(w, http.StatusForbidden, "这个段不在调用方的上下文视图里")
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "段不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": seg.ID, "kind": kindNames[seg.Kind], "role": seg.Role(),
		"content": seg.Blob, "tokens": seg.Tokens, "taint": seg.Taint})
}

// modifyView：POST /v1/agents/{id}/ctx → {"version", "refs", "budget", "tokens"}。
//   - {"op": "map" 或 "unmap", "refs": [段 ID…]}：map 时系统、共享、任务段已经在视图里就不重复映射；
//   - {"op": "budget", "budget": N}：改预算（0 表示不限），超了马上压缩；
//   - {"op": "compress"}：超预算时按算法 6.1 压缩，没超什么也不做。
func (s *Server) modifyView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.ctxAgent(w, r, id) {
		return
	}
	var req struct {
		Op     string   `json:"op"`
		Refs   []string `json:"refs"`
		Budget *int     `json:"budget"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var v *ctxmgr.View
	var err error
	switch req.Op {
	case "map":
		for _, ref := range req.Refs {
			if _, ok := s.LLM.Ctx.Get(ref); !ok {
				writeErr(w, http.StatusNotFound, "未知上下文句柄")
				return
			}
			if !s.LLM.Ctx.MayMap(id, ref) {
				writeErr(w, http.StatusForbidden, "未获授权的上下文段")
				return
			}
		}
		v, err = s.LLM.Ctx.Map(id, req.Refs...)
		if err == nil {
			// 映射进来的段（工具结果、别人发来的句柄）可能让视图超预算：马上压，视图任何时候都不超预算（第 6 章验收标准）
			if !s.fitView(w, r, id, 0) {
				return
			}
			v = s.LLM.Ctx.ViewOf(id)
		}
	case "unmap":
		v, err = s.LLM.Ctx.Unmap(id, req.Refs...)
	case "budget", "compress":
		if req.Op == "budget" {
			if req.Budget == nil || *req.Budget < 0 {
				writeErr(w, http.StatusBadRequest, "budget 需要一个不小于 0 的 token 数")
				return
			}
			if _, err := s.LLM.Ctx.SetBudget(id, *req.Budget); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		// 改了预算或者要求压缩：超预算就按算法 6.1 压到预算以内
		if !s.fitView(w, r, id, 0) {
			return
		}
		v = s.LLM.Ctx.ViewOf(id)
	default:
		writeJSON(w, http.StatusNotImplemented, Error{Error: "视图操作只支持 map、unmap、budget、compress", Path: r.Method + " " + r.URL.Path})
		return
	}
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v.Version, "refs": v.Refs, "budget": v.Budget,
		"tokens": s.LLM.Ctx.Tokens(v)})
}

// viewSeg 是 GET /v1/agents/{id}/ctx 里的一个段（不带正文）。
type viewSeg struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Role   string `json:"role"`
	Owner  string `json:"owner"`
	Tokens int    `json:"tokens"`
	Refs   int    `json:"refs"`
	Taint  bool   `json:"taint"`
	Full   string `json:"full,omitempty"` // 存根换出的完整段
}

// getView：GET /v1/agents/{id}/ctx（表 2.1 之外加的接口）→ 视图的版本、预算、token 数和段列表，
// 段按拼 prompt 的顺序，带引用计数。Agent 自己能看；不带 X-Agent-Id 的 root 运维客户端（tsctl ctx）也能看。
func (s *Server) getView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p, _ := r.Context().Value(peerKey{}).(peer)
	if r.Header.Get("X-Agent-Id") == "" && p.uid == 0 {
		if s.LLM == nil || s.LLM.Ctx == nil {
			notImplemented(w, r)
			return
		}
	} else if !s.ctxAgent(w, r, id) {
		return
	}
	m := s.LLM.Ctx
	v := m.ViewOf(id)
	segs := []viewSeg{}
	for _, ref := range m.Order(v) {
		seg, _ := m.Get(ref)
		segs = append(segs, viewSeg{ID: seg.ID, Kind: kindNames[seg.Kind], Role: seg.Role(), Owner: seg.Owner,
			Tokens: seg.Tokens, Refs: seg.Refs, Taint: seg.Taint, Full: seg.Full})
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": id, "version": v.Version, "budget": v.Budget,
		"tokens": m.Tokens(v), "segments": segs, "blobs": m.Blobs()})
}
