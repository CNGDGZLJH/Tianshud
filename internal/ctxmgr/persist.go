package ctxmgr

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 的 SQLite 驱动，和 internal/store 一样
)

// 6.9 节第 1、2 步：正文按 SHA-256 存在 blobs/，段的元数据和引用计数进 SQLite，
// 视图每改一次存一个版本进 view_versions。库是数据目录下单独的 ctx.db，
// 不和 tianshu.db（刘金河的 ACB、迁移、检查点）共表，各管各的结构。

const ctxSchema = `
CREATE TABLE IF NOT EXISTS segments (
	id      TEXT PRIMARY KEY,
	kind    INTEGER NOT NULL,
	role    TEXT NOT NULL,
	owner   TEXT NOT NULL DEFAULT '',
	taint   INTEGER NOT NULL DEFAULT 0,
	blob    TEXT NOT NULL,
	tokens  INTEGER NOT NULL,
	refs    INTEGER NOT NULL DEFAULT 0,
	full    TEXT NOT NULL DEFAULT '',
	seq     INTEGER NOT NULL,
	created TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS seg_blob ON segments(blob);
CREATE TABLE IF NOT EXISTS view_versions (
	agent   TEXT NOT NULL,
	version INTEGER NOT NULL,
	budget  INTEGER NOT NULL,
	refs    TEXT NOT NULL,
	at      TEXT NOT NULL,
	PRIMARY KEY (agent, version)
);
`

// Open 打开（或新建）dir 下的上下文存储：dir/ctx.db 和 dir/blobs/，并恢复段和每个 Agent 的当前视图。
// 引用计数按恢复出的当前视图和存根重新数一遍，库里记的数只作参考。
func Open(dir string) (*Manager, error) {
	blobDir := filepath.Join(dir, "blobs")
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		return nil, fmt.Errorf("ctxmgr: 建 blobs 目录: %w", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "ctx.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;", ctxSchema} {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("ctxmgr: 初始化 ctx.db: %w", err)
		}
	}
	m := NewManager()
	m.db, m.blobDir = db, blobDir
	if err := m.load(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return m, nil
}

// load 从库里恢复段的元数据（正文用到时再读）和每个 Agent 最新版本的视图。
func (m *Manager) load() error {
	rows, err := m.db.Query(`SELECT id,kind,role,owner,taint,blob,tokens,refs,full,seq FROM segments ORDER BY seq`)
	if err != nil {
		return fmt.Errorf("ctxmgr: 读段: %w", err)
	}
	stored := map[string]int{}
	for rows.Next() {
		s := &Segment{}
		var taint int
		if err := rows.Scan(&s.ID, &s.Kind, &s.role, &s.Owner, &taint, &s.BlobID, &s.Tokens, &s.Refs, &s.Full, &s.seq); err != nil {
			_ = rows.Close()
			return fmt.Errorf("ctxmgr: 读段: %w", err)
		}
		s.Taint = taint != 0
		stored[s.ID] = s.Refs
		s.Refs = 0
		m.segs[s.ID] = s
		m.seq = max(m.seq, s.seq)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = m.db.Query(`SELECT v.agent,v.version,v.budget,v.refs FROM view_versions v
		WHERE v.version = (SELECT MAX(version) FROM view_versions WHERE agent = v.agent)`)
	if err != nil {
		return fmt.Errorf("ctxmgr: 读视图: %w", err)
	}
	for rows.Next() {
		v := &View{}
		var refs string
		if err := rows.Scan(&v.Agent, &v.Version, &v.Budget, &refs); err != nil {
			_ = rows.Close()
			return fmt.Errorf("ctxmgr: 读视图: %w", err)
		}
		if err := json.Unmarshal([]byte(refs), &v.Refs); err != nil {
			_ = rows.Close()
			return fmt.Errorf("ctxmgr: 视图 %s 的引用列表坏了: %w", v.Agent, err)
		}
		m.views[v.Agent] = v
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// 重新数引用：当前视图里的每次出现，加上活着的存根对完整段的引用
	for _, v := range m.views {
		for _, id := range v.Refs {
			if s := m.segs[id]; s != nil {
				s.Refs++
			}
		}
	}
	for _, s := range m.segs {
		if s.Full != "" {
			if f := m.segs[s.Full]; f != nil {
				f.Refs++
			}
		}
	}
	now := m.now()
	for _, s := range m.segs {
		s.unrefAt = now // 重启后给没人引用的段一个完整的宽限期
		if stored[s.ID] != s.Refs {
			m.dirty(s)
		}
	}
	return nil
}

// Close 停掉后台回收并关闭库。只放内存的管理器什么也不做。
func (m *Manager) Close() error {
	if m.stopGC != nil {
		close(m.stopGC)
		<-m.gcDone
		m.stopGC = nil
	}
	if m.db == nil {
		return nil
	}
	return m.db.Close()
}

// saveSegment 把新段写进 blobs/（同一份正文只写一次）和 segments 表。调用方持锁。
func (m *Manager) saveSegment(s *Segment) error {
	if m.db == nil {
		return nil
	}
	if err := m.writeBlob(s.BlobID, s.Blob); err != nil {
		return err
	}
	taint := 0
	if s.Taint {
		taint = 1
	}
	_, err := m.db.Exec(`INSERT OR IGNORE INTO segments(id,kind,role,owner,taint,blob,tokens,refs,full,seq,created)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, s.ID, s.Kind, s.role, s.Owner, taint, s.BlobID, s.Tokens, s.Refs, s.Full, s.seq,
		m.now().UTC().Format(time.RFC3339Nano))
	return err
}

// writeBlob 原子地写一份正文：先写临时文件再改名，已存在就不写。
func (m *Manager) writeBlob(id, content string) error {
	path := filepath.Join(m.blobDir, id)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	tmp, err := os.CreateTemp(m.blobDir, ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(content)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	return os.Rename(tmp.Name(), path)
}

// loadBlob 正文不在内存时从 blobs/ 读回。调用方持锁。
func (m *Manager) loadBlob(s *Segment) {
	if s.Blob != "" || m.blobDir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(m.blobDir, s.BlobID))
	if err != nil {
		slog.Error("读上下文段正文失败", "seg", s.ID, "err", err)
		return
	}
	s.Blob = string(b)
}

// dirty 把段的引用计数写回库。调用方持锁。
func (m *Manager) dirty(s *Segment) {
	if m.db == nil {
		return
	}
	if _, err := m.db.Exec(`UPDATE segments SET refs=? WHERE id=?`, s.Refs, s.ID); err != nil {
		slog.Error("更新段引用计数失败", "seg", s.ID, "err", err)
	}
}

// saveVersion 保存视图的一个版本。调用方持锁。
func (m *Manager) saveVersion(v *View) error {
	if m.db == nil {
		m.hist[v.Agent] = append(m.hist[v.Agent], copyView(v))
		return nil
	}
	refs, err := json.Marshal(v.Refs)
	if err != nil {
		return err
	}
	if v.Refs == nil {
		refs = []byte("[]")
	}
	_, err = m.db.Exec(`INSERT INTO view_versions(agent,version,budget,refs,at) VALUES(?,?,?,?,?)`,
		v.Agent, v.Version, v.Budget, string(refs), m.now().UTC().Format(time.RFC3339Nano))
	return err
}

// ViewAt 返回 Agent 视图的某个旧版本（检查点回滚、对照实验用）。
func (m *Manager) ViewAt(agent string, version int) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.viewAtLocked(agent, version)
}

func (m *Manager) viewAtLocked(agent string, version int) (*View, error) {
	if m.db == nil {
		for _, v := range m.hist[agent] {
			if v.Version == version {
				return copyView(v), nil
			}
		}
		return nil, fmt.Errorf("ctxmgr: %s 没有版本 %d 的视图", agent, version)
	}
	v := &View{Agent: agent, Version: version}
	var refs string
	err := m.db.QueryRow(`SELECT budget,refs FROM view_versions WHERE agent=? AND version=?`, agent, version).
		Scan(&v.Budget, &refs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("ctxmgr: %s 没有版本 %d 的视图", agent, version)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(refs), &v.Refs); err != nil {
		return nil, err
	}
	return v, nil
}

// Rollback 把 Agent 的当前视图恢复成某个旧版本的内容（作为一个新版本），引用计数相应调整。
// 旧版本里的段已经被回收时返回错误，当前视图不变。
func (m *Manager) Rollback(agent string, version int) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.viewAtLocked(agent, version)
	if err != nil {
		return nil, err
	}
	for _, id := range old.Refs {
		if _, ok := m.segs[id]; !ok {
			return nil, fmt.Errorf("ctxmgr: 版本 %d 引用的段 %s 已经回收", version, id)
		}
	}
	cur := m.currentLocked(agent)
	nv := &View{Agent: agent, Version: cur.Version + 1, Budget: old.Budget, Refs: old.Refs}
	for _, id := range nv.Refs {
		m.refLocked(id, 1)
	}
	for _, id := range cur.Refs {
		m.refLocked(id, -1)
	}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}
