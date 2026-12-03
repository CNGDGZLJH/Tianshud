package ctxmgr

import (
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// DefaultGrace 是段的引用计数降到 0 以后、被回收之前的宽限期。
// 新建还没映射的段（比如刚建好、正要随消息发出去的段）引用计数也是 0，靠它保住。
const DefaultGrace = 10 * time.Minute

// Collect 回收引用计数为 0 且超过宽限期的段，返回回收了几个。
// 正文在没有别的段用它时才从 blobs/ 删掉。存根被回收时，它占着的完整段引用计数减一，
// 完整段等下一轮再看。
func (m *Manager) Collect(grace time.Duration) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var dead []*Segment
	for _, s := range m.segs {
		if s.Refs == 0 && now.Sub(s.unrefAt) >= grace {
			dead = append(dead, s)
		}
	}
	for _, s := range dead {
		delete(m.segs, s.ID)
		if s.Full != "" {
			m.refLocked(s.Full, -1)
		}
		if m.db != nil {
			if _, err := m.db.Exec(`DELETE FROM segments WHERE id=?`, s.ID); err != nil {
				slog.Error("删除上下文段失败", "seg", s.ID, "err", err)
			}
		}
	}
	if m.blobDir != "" {
		used := map[string]bool{}
		for _, s := range m.segs {
			used[s.BlobID] = true
		}
		for _, s := range dead {
			if used[s.BlobID] {
				continue
			}
			used[s.BlobID] = true // 同一份正文只删一次
			if err := os.Remove(filepath.Join(m.blobDir, s.BlobID)); err != nil && !os.IsNotExist(err) {
				slog.Error("删除上下文正文失败", "blob", s.BlobID, "err", err)
			}
		}
	}
	return len(dead)
}

// StartGC 起后台回收：每隔 interval 调一次 Collect(grace)。Close 时停下。
func (m *Manager) StartGC(interval, grace time.Duration) {
	if m.stopGC != nil {
		return
	}
	m.stopGC, m.gcDone = make(chan struct{}), make(chan struct{})
	stop, done := m.stopGC, m.gcDone
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if n := m.Collect(grace); n > 0 {
					slog.Info("回收了没人引用的上下文段", "n", n)
				}
			}
		}
	}()
}
