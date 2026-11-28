package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	if s.Events == nil || s.ST == nil {
		notImplemented(w, r)
		return
	}
	a, status, reason := s.callerAgent(r, r.Header.Get("X-Agent-Id"))
	if a == nil {
		writeErr(w, status, reason)
		return
	}
	ch, cancel := s.Events.SubscribeAgent(a.ID, 32)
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
