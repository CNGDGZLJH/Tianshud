package api

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
)

// ToolService 由守护进程在监听前配置。结果段与后续上下文操作共用同一 Manager。
type ToolService struct {
	Executor *policy.Executor
	Results  *ctxmgr.Manager
	Audit    *obs.ToolAudit
}

func peerGroup(socket int, pid int32) string {
	// 连接排队时发送方可能已退出。固定这条连接的对端，再确认读到的 PID 尚未被复用。
	fd, err := unix.GetsockoptInt(socket, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if err != nil {
		return ""
	}
	defer func() { _ = unix.Close(fd) }()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	if n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0); err != nil || n != 0 {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if group, ok := strings.CutPrefix(line, "0::/"); ok {
			return "/sys/fs/cgroup/" + group
		}
	}
	return ""
}

func (s *Server) callerAgent(r *http.Request, id string) (*acb.ACB, int, string) {
	p, ok := r.Context().Value(peerKey{}).(peer)
	if id == "" || !ok || p.pid <= 0 || p.group == "" || r.Header.Get("X-Agent-Id") != id {
		return nil, http.StatusForbidden, "调用方身份不匹配"
	}
	a, err := s.ST.GetACB(id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, http.StatusInternalServerError, "读取 Agent 身份失败"
	}
	if a == nil || a.ID != id || p.group != a.CgroupPath || a.State == acb.Exited || a.State == acb.Failed {
		return nil, http.StatusForbidden, "调用方不属于该活动 Agent"
	}
	return a, http.StatusOK, ""
}

func (s *Server) runTool(w http.ResponseWriter, r *http.Request) {
	t := s.Tools
	if t == nil || t.Results == nil || t.Executor == nil || t.Audit == nil || s.ST == nil {
		notImplemented(w, r)
		return
	}
	id := r.PathValue("id")
	a, status, reason := s.callerAgent(r, id)
	if a == nil {
		outcome := "denied"
		if status == http.StatusInternalServerError {
			outcome = "error"
		}
		t.replyError(w, "", "", "", status, outcome, reason)
		return
	}
	var req struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	}
	if err := decode(w, r, &req); err != nil || req.Name == "" || len(req.Name) > 128 {
		t.replyError(w, id, a.Role, "", 400, "invalid", "工具请求需要有效的名称和参数")
		return
	}
	if s.LC != nil {
		if err := s.LC.AddToolCall(id); err != nil {
			slog.Warn("记工具调用次数失败", "agent", id, "err", err)
		}
	}
	if req.Name == "ctx_read" {
		t.ctxRead(w, id, a.Role, req.Args)
		return
	}
	res, err := t.Executor.RunTool(r.Context(), id, a.Role, req.Name, req.Args)
	switch {
	case errors.Is(err, policy.ErrApprovalRequired):
		t.replyError(w, id, a.Role, req.Name, 403, "approval_required", "上下文里有不可信内容，此工具需要人工审批（审批入口未开放，已拒绝）")
	case errors.Is(err, policy.ErrToolDenied):
		t.replyError(w, id, a.Role, req.Name, 403, "denied", err.Error())
	case errors.Is(err, sandbox.ErrInputNotAssigned):
		t.replyError(w, id, a.Role, req.Name, 403, "denied", "该输入未分配给此 Agent")
	case errors.Is(err, policy.ErrToolArgs):
		t.replyError(w, id, a.Role, req.Name, 400, "invalid", "工具参数无效")
	case errors.Is(err, policy.ErrToolUnavailable):
		t.replyError(w, id, a.Role, req.Name, 503, "unavailable", "所需的工具执行器未就绪")
	case res.TimedOut:
		t.replyError(w, id, a.Role, req.Name, 504, "timeout", "工具执行超时")
	case err != nil:
		t.replyError(w, id, a.Role, req.Name, 500, "error", "工具执行失败")
	case res.ExitCode != 0:
		// 命令跑完但退出码非零（测试没过、补丁打不上）：输出照样存段、返回句柄，
		// 调用方按 exit_code 判断成败，失败日志可以用句柄交给别的 Agent。
		if t.record(w, id, a.Role, req.Name, "nonzero", fmt.Sprintf("退出码 %d", res.ExitCode)) {
			t.replyResult(w, id, req.Name, string(res.Stdout)+string(res.Stderr), res.ExitCode)
		}
	default:
		// 标准错误和非零退出时一样接在后面：L1 的执行器已经把两路合在 Stdout 里，L3 的 guest 分开交回，
		// 以前成功时只取 Stdout，L3 里命令的警告、git 的提示都丢了（12.16 补审）。
		if t.record(w, id, a.Role, req.Name, "ok", "") {
			t.replyResult(w, id, req.Name, string(res.Stdout)+string(res.Stderr), 0)
		}
	}
}

// replyResult 把工具输出存成段并返回句柄。超过 2000 token 的输出换出，句柄是存根（6.5 节）；
// 段归调用方所有，带 Taint。
func (t *ToolService) replyResult(w http.ResponseWriter, agent, tool, output string, exitCode int) {
	handle, swapped := t.Results.PutToolResult(agent, tool, output)
	writeJSON(w, http.StatusOK, map[string]any{"handle": handle, "swapped": swapped, "exit_code": exitCode})
}

// ctxRead 是内置工具 ctx_read（6.5 节）：{"id": 段 ID, "start": 起始行, "end": 结束行} → 读到的几行存成工具结果段。
// 不经沙箱：它只读调用方视图里有的段（或视图里存根换出的完整段），所有角色都能用。
func (t *ToolService) ctxRead(w http.ResponseWriter, agent, role string, args map[string]any) {
	seg, _ := args["id"].(string)
	num := func(k string) int {
		f, _ := args[k].(float64) // JSON 数字解出来是 float64
		return int(f)
	}
	if seg == "" {
		t.replyError(w, agent, role, "ctx_read", 400, "invalid", "ctx_read 需要参数 id")
		return
	}
	text, err := t.Results.ReadLines(agent, seg, num("start"), num("end"))
	switch {
	case errors.Is(err, ctxmgr.ErrNoAccess):
		t.replyError(w, agent, role, "ctx_read", 403, "denied", "这个段不在调用方的上下文视图里")
	case err != nil:
		t.replyError(w, agent, role, "ctx_read", 404, "invalid", "段不存在")
	default:
		if t.record(w, agent, role, "ctx_read", "ok", "") {
			handle, swapped := t.Results.PutToolResult(agent, "ctx_read", text)
			writeJSON(w, http.StatusOK, map[string]any{"handle": handle, "swapped": swapped})
		}
	}
}

func (t *ToolService) replyError(w http.ResponseWriter, agent, role, tool string, status int, outcome, reason string) {
	if t.record(w, agent, role, tool, outcome, reason) {
		writeErr(w, status, reason)
	}
}

func (t *ToolService) record(w http.ResponseWriter, agent, role, tool, outcome, reason string) bool {
	write := t.Audit.Record
	if (outcome == "ok" || outcome == "nonzero") && t.Executor != nil && t.Executor.Policies.AuditDenyOnly(role) {
		write = t.Audit.Notify // audit: deny_only：跑完的调用不落盘，拒绝和出错照记
	}
	if err := write(agent, role, tool, outcome, reason); err != nil {
		slog.Error("工具调用审计失败", "err", err)
		writeErr(w, http.StatusInternalServerError, "工具调用审计失败")
		return false
	}
	return true
}

// ViewTainted 报告 Agent 当前视图里有没有不可信段（工具输出、外部内容；换出的存根沿用原段的标记）。
func (t *ToolService) ViewTainted(agent string) bool {
	for _, id := range t.Results.ViewOf(agent).Refs {
		if seg, ok := t.Results.Get(id); ok && seg.Taint {
			return true
		}
	}
	return false
}
