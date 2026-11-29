package lifecycle

import (
	"log/slog"
	"tianshu/internal/acb"
)

// 一个等待周期覆盖同一 Agent 同时阻塞的所有 recv。
type recvWait struct{ count int }

func (m *Manager) BeginRecvWait(id string) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.acbs[id]
	if a == nil {
		return nil
	}
	w := m.recvWaits[id]
	if w == nil {
		if a.State != acb.Ready && a.State != acb.Thinking {
			return nil
		}
		if err := m.transitLocked(a, acb.Waiting, "bus-recv"); err != nil {
			slog.Error("记录收信等待失败", "id", id, "err", err)
			return nil
		}
		w = &recvWait{}
		m.recvWaits[id] = w
	}
	w.count++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		// 中途退出、挂起或重启后，旧请求不能唤醒新状态。
		if m.recvWaits[id] != w {
			return
		}
		w.count--
		if w.count == 0 {
			if err := m.transitLocked(a, acb.Ready, "bus-wake"); err != nil {
				slog.Error("记录收信唤醒失败", "id", id, "err", err)
			}
		}
	}
}
