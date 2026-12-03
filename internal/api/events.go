package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// operatorPeer 判断请求是否来自本机运维：root、不在任何 Agent 的 cgroup 里、也不带
// X-Agent-Id（和 !19 里总线的运维判断一致）。观测面板（8.7 节）用它订阅全部 Agent 的事件。
func operatorPeer(r *http.Request) bool {
	p, ok := r.Context().Value(peerKey{}).(peer)
	if !ok || p.pid <= 0 || r.Header.Get("X-Agent-Id") != "" || strings.Contains(p.group, "/tianshu/") {
		return false
	}
	return p.uid == 0
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	if s.Events == nil || s.ST == nil {
		notImplemented(w, r)
		return
	}
	// 运维订阅全部事件；Agent 只能订阅自己的事件。
	agent, buf := "", 256
	if !operatorPeer(r) {
		a, status, reason := s.callerAgent(r, r.Header.Get("X-Agent-Id"))
		if a == nil {
			writeErr(w, status, reason)
			return
		}
		agent, buf = a.ID, 32
	}
	ch, cancel := s.Events.SubscribeAgent(agent, buf)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	// 订阅建好就发响应头，客户端可随即在另一条连接发起工具调用。
	if err := rc.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(e)
			if err != nil {
				slog.Error("编码实时事件失败", "seq", e.Seq, "err", err)
				return
			}
			// 只限制单帧写入；空闲订阅可以一直等待下一次工具调用。
			if err := rc.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, data); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			if err := rc.SetWriteDeadline(time.Time{}); err != nil {
				return
			}
		}
	}
}
