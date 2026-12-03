package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/gateway"
	"tianshu/internal/obs"
)

// LLMService 是模型调用（POST /v1/agents/{id}/llm）的依赖，由守护进程在监听前配置。
// Ctx 要和 ToolService.Results 是同一个 Manager，工具结果段才能映射进视图。
// 负责人：安南（internal/gateway、internal/ctxmgr）。
type LLMService struct {
	Gateway        *gateway.Gateway
	Ctx            *ctxmgr.Manager
	SummaryBackend string // 压缩时做摘要用的后端，空表示默认后端
}

type llmReq struct {
	Tools     []string          `json:"tools"`              // 本轮可用的工具名，提示给模型
	Messages  []gateway.Message `json:"messages,omitempty"` // 新消息，先追加进视图再拼 prompt
	Backend   string            `json:"backend,omitempty"`  // 指定后端，为空时用默认后端
	MaxTokens int               `json:"max_tokens,omitempty"`
}

type llmResp struct {
	Text     string            `json:"text"`
	ToolCall *gateway.ToolCall `json:"tool_call"` // 不调用工具时为 null
	Usage    gateway.Usage     `json:"usage"`
	Backend  string            `json:"backend"`
}

// callLLM：核对调用方身份 → READY 转 THINKING → 新消息进视图 → 按视图拼 messages 经网关发出 →
// 回复存成历史段追加进视图、用量记进 ACB → 返回正文或解析出的工具调用。
func (s *Server) callLLM(w http.ResponseWriter, r *http.Request) {
	svc := s.LLM
	if svc == nil || svc.Gateway == nil || svc.Ctx == nil || s.ST == nil {
		notImplemented(w, r)
		return
	}
	id := r.PathValue("id")
	a, status, reason := s.callerAgent(r, id)
	if a == nil {
		writeErr(w, status, reason)
		return
	}
	var req llmReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "模型调用请求格式不对: "+err.Error())
		return
	}
	if s.LC != nil && a.State != acb.Thinking {
		if err := s.LC.Transit(id, acb.Thinking, "llm"); err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
	}
	if len(req.Messages) > 0 {
		in := make([]ctxmgr.Message, len(req.Messages))
		for i, m := range req.Messages {
			in[i] = ctxmgr.Message{Role: m.Role, Content: m.Content}
		}
		if _, err := svc.Ctx.Import(id, in); err != nil { // system 成共享段，tool 带 Taint，其余是私有历史
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	// 超预算先按算法 6.1 压缩（6.5 节），压完再拼 prompt
	if !s.fitView(w, r, id, a.Priority) {
		return
	}
	view := svc.Ctx.ViewOf(id)
	msgs := make([]gateway.Message, 0, len(view.Refs)+1)
	for _, m := range svc.Ctx.Assemble(view) {
		if m.Role == "tool" {
			// 工具结果段没有 tool_call_id，OpenAI 格式的后端不收 role=tool 的游离消息，按用户消息发
			m = ctxmgr.Message{Role: "user", Content: "工具结果：\n" + m.Content}
		}
		msgs = append(msgs, gateway.Message{Role: m.Role, Content: m.Content})
	}
	if len(msgs) == 0 {
		writeErr(w, http.StatusBadRequest, "上下文视图是空的：先用 POST /v1/ctx/segments 和 /v1/agents/{id}/ctx 加内容，或在请求里带 messages")
		return
	}
	if p := gateway.ToolPrompt(req.Tools); p != "" {
		msgs = append(msgs, gateway.Message{Role: "system", Content: p})
	}
	res, err := svc.Gateway.Call(r.Context(), gateway.Request{
		Agent: id, Priority: a.Priority, Backend: req.Backend, Messages: msgs, MaxTokens: req.MaxTokens,
		Tools: req.Tools, Prefix: svc.Ctx.Order(view),
	})
	switch {
	case errors.Is(err, gateway.ErrTokenBudget):
		writeErr(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, gateway.ErrUnknownBackend):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	hist := res.Text
	if hist == "" && res.ToolCall != nil {
		hist = res.ToolCall.History()
	}
	if _, err := svc.Ctx.AppendTo(id, svc.Ctx.Put(ctxmgr.History, "assistant", id, hist)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 回复写回视图后也可能超预算，同样马上压，不等下一次调用
	if !s.fitView(w, r, id, a.Priority) {
		return
	}
	if s.LC != nil {
		if err := s.LC.AddLLMUsage(id, res.Usage.PromptTokens, res.Usage.CachedTokens(), res.Usage.CompletionTokens); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, llmResp{Text: res.Text, ToolCall: res.ToolCall, Usage: res.Usage, Backend: res.Backend})
}

// summarizer 用模型网关做摘要（6.9 节第 5 步的提示词），用量记进 Agent 的 ACB。没有网关时返回 nil（跳过摘要）。
func (s *Server) summarizer(ctx context.Context, agent string, priority int) ctxmgr.Summarizer {
	svc := s.LLM
	if svc == nil || svc.Gateway == nil {
		return nil
	}
	return func(msgs []ctxmgr.Message) (string, error) {
		var b strings.Builder
		for _, m := range msgs {
			fmt.Fprintf(&b, "【%s】%s\n", m.Role, m.Content)
		}
		res, err := svc.Gateway.Call(ctx, gateway.Request{
			Agent: agent, Priority: priority, Backend: svc.SummaryBackend, MaxTokens: 600,
			Messages: []gateway.Message{{Role: "system", Content: ctxmgr.SummaryPrompt}, {Role: "user", Content: b.String()}},
		})
		if err != nil {
			return "", err
		}
		if s.LC != nil {
			_ = s.LC.AddLLMUsage(agent, res.Usage.PromptTokens, res.Usage.CachedTokens(), res.Usage.CompletionTokens)
		}
		return res.Text, nil
	}
}

// fitView 压缩 Agent 的视图（没超预算时什么也不做），压了就发 ctx.compressed 事件。失败时已写好错误响应。
func (s *Server) fitView(w http.ResponseWriter, r *http.Request, agent string, priority int) bool {
	res, err := s.LLM.Ctx.Fit(agent, s.summarizer(r.Context(), agent, priority))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if res.SummaryErr != nil {
		slog.Warn("上下文摘要失败，退到重置", "agent", agent, "err", res.SummaryErr)
	}
	if res.Compressed() && s.Events != nil {
		s.Events.Publish(obs.Event{Kind: "ctx.compressed", Agent: agent, Data: map[string]any{
			"before": res.Before, "after": res.After, "steps": res.Steps, "version": res.Version,
		}})
	}
	return true
}
