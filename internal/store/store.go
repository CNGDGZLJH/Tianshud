// Package store 提供 tianshud 的持久层：SQLite（modernc 纯 Go 驱动，无 cgo）。
// 按规划 v0.2 第 3 章步骤 1：三张表 acb / transitions(只追加) / checkpoints，WAL 模式。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"tianshu/internal/acb"
)

// Store 包住一个 SQLite 库。tianshud 是唯一写者；连接池限 1 条连接，
// 既避免 :memory: 库跨连接不可见，也让 WAL 下的写序列化零竞争。
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS role_estimates (role TEXT PRIMARY KEY, seconds REAL NOT NULL, memory_bytes REAL NOT NULL);
CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS acb (
	id      TEXT PRIMARY KEY,
	state   TEXT NOT NULL,
	updated TEXT NOT NULL,
	json    TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS transitions (
	seq      INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id TEXT NOT NULL,
	from_s   TEXT NOT NULL,
	to_s     TEXT NOT NULL,
	reason   TEXT NOT NULL DEFAULT '',
	at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS tr_agent ON transitions(agent_id);
CREATE TABLE IF NOT EXISTS checkpoints (
	seq      INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id TEXT NOT NULL,
	step     INTEGER NOT NULL,
	blob     TEXT NOT NULL,
	at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS ck_agent ON checkpoints(agent_id);
CREATE TABLE IF NOT EXISTS meta (
	k TEXT PRIMARY KEY,
	v INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	id        TEXT PRIMARY KEY,
	to_agent  TEXT NOT NULL,
	topic     TEXT NOT NULL DEFAULT '',
	json      TEXT NOT NULL,
	delivered INTEGER NOT NULL DEFAULT 0,
	at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS msg_pending ON messages(delivered, to_agent);
`

// Open 打开（或创建）path 处的库并建表。path 传 ":memory:" 得到进程内临时库（测试用）。
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("wal: %w", err)
	}
	if _, err := db.Exec("PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---- ACB ----

// PutACB 以 JSON 整块 UPSERT。调用方（lifecycle）负责持锁，保证读改写原子。
func (s *Store) PutACB(a *acb.ACB) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO acb(id,state,updated,json) VALUES(?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET state=excluded.state, updated=excluded.updated, json=excluded.json`,
		a.ID, string(a.State), a.Updated.UTC().Format(time.RFC3339Nano), string(b))
	return err
}

// GetACB 读单个 ACB；不存在返回 sql.ErrNoRows 包装。
func (s *Store) GetACB(id string) (*acb.ACB, error) {
	var raw string
	err := s.db.QueryRow(`SELECT json FROM acb WHERE id=?`, id).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var a acb.ACB
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// ListACB 返回全部 ACB（含已 EXITED；过滤由上层做）。
func (s *Store) ListACB() ([]*acb.ACB, error) {
	rows, err := s.db.Query(`SELECT json FROM acb ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*acb.ACB
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var a acb.ACB
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}

// ---- transitions（只追加，永不 UPDATE/DELETE）----

// Transition 是一条状态迁移记录。
type Transition struct {
	Seq      int64
	AgentID  string
	From, To acb.State
	Reason   string
	At       time.Time
}

// AppendTransition 追加一条迁移记录。lifecycle.Transit 每次必须调用它。
func (s *Store) AppendTransition(agentID string, from, to acb.State, reason string) error {
	_, err := s.db.Exec(
		`INSERT INTO transitions(agent_id,from_s,to_s,reason,at) VALUES(?,?,?,?,?)`,
		agentID, string(from), string(to), reason, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Transitions 返回某 Agent 的完整迁移历史（审计与回放用）。
func (s *Store) Transitions(agentID string) ([]Transition, error) {
	rows, err := s.db.Query(
		`SELECT seq,agent_id,from_s,to_s,reason,at FROM transitions WHERE agent_id=? ORDER BY seq`, agentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Transition
	for rows.Next() {
		var t Transition
		var at string
		if err := rows.Scan(&t.Seq, &t.AgentID, &t.From, &t.To, &t.Reason, &at); err != nil {
			return nil, err
		}
		t.At, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---- checkpoints ----

// Checkpoint 是一次步级快照记录（第 5 章回滚用；blob 内容由上层定义）。
type Checkpoint struct {
	Seq     int64
	AgentID string
	Step    int
	Blob    string
	At      time.Time
}

// SaveCheckpoint 追加一个检查点。
func (s *Store) SaveCheckpoint(agentID string, step int, blob string) error {
	_, err := s.db.Exec(
		`INSERT INTO checkpoints(agent_id,step,blob,at) VALUES(?,?,?,?)`,
		agentID, step, blob, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// LastCheckpoint 返回最近检查点；没有则 sql.ErrNoRows。
func (s *Store) LastCheckpoint(agentID string) (*Checkpoint, error) {
	var c Checkpoint
	var at string
	err := s.db.QueryRow(
		`SELECT seq,agent_id,step,blob,at FROM checkpoints WHERE agent_id=? ORDER BY seq DESC LIMIT 1`,
		agentID).Scan(&c.Seq, &c.AgentID, &c.Step, &c.Blob, &at)
	if err != nil {
		return nil, err
	}
	c.At, _ = time.Parse(time.RFC3339Nano, at)
	return &c, nil
}

// ---- 发号器 ----

// NextSeq 原子递增 meta 里的键（如 "agent_seq"、"task_seq"）并返回新值。
func (s *Store) NextSeq(key string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var v int
	err = tx.QueryRow(`SELECT v FROM meta WHERE k=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		v = 0
	} else if err != nil {
		return 0, err
	}
	v++
	if _, err := tx.Exec(
		`INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, v); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return v, nil
}
