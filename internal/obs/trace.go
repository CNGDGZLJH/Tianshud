package obs

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 和 internal/store 同一个驱动，不引入新依赖
)

// Tracer 把运行时事件和 kernel.* 事件按「任务 → Agent → 步骤 → 工具调用 → 进程」串成树，
// 存进单独的 SQLite 库（规划书 8.7 节）。负责人：王浩（安南代为推进）。
//
// 树怎么长出来：
//   - Agent 节点第一次见到它的事件时建，父节点按 Lookup 给出的任务（没有任务时挂在父 Agent 下）；
//   - 步骤：每条 llm.call 开一个新步骤，之后的工具调用和进程都挂在这个步骤下（第一次模型调用之前是第 0 步）；
//   - 工具调用：policy.Executor 在调用开始、结束时经 ToolStart 报告；tool.call、policy.deny 审计事件挂到
//     这个 Agent 最近一次同名工具调用上（审计事件和结束回调走两条通道，先后不定，所以按名字认，不按「刚结束」认）；
//   - 进程：kernel.proc.exec 开一个进程节点。事件带 call（来自工具调用的 cgroup）就挂在那次工具调用下，
//     否则挂在 Agent 当前的步骤下；同一进程后来的 kernel.* 事件（写打开、LSM 拒绝、退出）都挂在这个进程节点上。
//
// 写库在一个后台协程里按批进行，Hub 订阅通道满了会丢事件（和其他订阅者一样，不拖慢发布方）。
type Tracer struct {
	db     *sql.DB
	lookup func(agent string) (task, parent string, ok bool)
	ops    chan func(*traceTx)
	seq    atomic.Int64
	cancel func()
	done   chan struct{}

	// 下面这些只在后台协程里读写
	agents map[string]int64     // Agent → 节点
	steps  map[string]stepState // Agent → 当前步骤
	procs  map[procKey]int64    // 还没退出的进程 → 节点

	Dropped atomic.Int64 // 订阅通道满了丢掉的事件数（估计值，按序号空洞算）
}

type stepState struct {
	id int64
	n  int
}

type procKey struct {
	agent string
	pid   int64
}

const traceSchema = `
CREATE TABLE IF NOT EXISTS spans (
	id     INTEGER PRIMARY KEY,
	parent INTEGER REFERENCES spans(id),
	kind   TEXT NOT NULL,          -- task、agent、step、tool、proc
	key    TEXT NOT NULL UNIQUE,   -- task:<id>、agent:<id>、step:<agent>:<n>、tool:<调用号>、proc:<agent>:<pid>:<序号>
	agent  TEXT NOT NULL DEFAULT '',
	name   TEXT NOT NULL DEFAULT '',
	start  TEXT NOT NULL DEFAULT '',
	end    TEXT NOT NULL DEFAULT '',
	attrs  TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS span_parent ON spans(parent);
CREATE INDEX IF NOT EXISTS span_agent ON spans(agent, kind);
CREATE TABLE IF NOT EXISTS events (
	seq    INTEGER PRIMARY KEY,    -- Hub 的序号，和 GET /v1/events、审计日志里的一致
	time   TEXT NOT NULL,
	kind   TEXT NOT NULL,
	agent  TEXT NOT NULL DEFAULT '',
	span   INTEGER REFERENCES spans(id),
	data   TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS event_span ON events(span);
`

// OpenTracer 打开（或创建）path 处的库，订阅 hub，开始记树。lookup 由服务端提供：Agent 属于哪个任务、父 Agent 是谁。
func OpenTracer(path string, hub *Hub, lookup func(agent string) (task, parent string, ok bool)) (*Tracer, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;", "PRAGMA synchronous=NORMAL;", traceSchema} {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("任务树库 %s: %w", path, err)
		}
	}
	t := &Tracer{
		db: db, lookup: lookup, ops: make(chan func(*traceTx), 4096), done: make(chan struct{}),
		agents: map[string]int64{}, steps: map[string]stepState{}, procs: map[procKey]int64{},
	}
	var max sql.NullInt64
	_ = db.QueryRow("SELECT MAX(CAST(substr(key, 6) AS INTEGER)) FROM spans WHERE kind = 'tool'").Scan(&max)
	t.seq.Store(max.Int64) // 重启后工具调用号接着编，不和库里已有的撞
	events, cancel := hub.Subscribe(8192)
	t.cancel = cancel
	go t.loop(events)
	return t, nil
}

// Close 停止订阅，写完已收到的事件后关库。
func (t *Tracer) Close() error {
	t.cancel()
	<-t.done
	return t.db.Close()
}

// ToolStart 记一次工具调用的开始，返回调用号（tool-<n>）和结束时的回调。
// exit 是工具的退出码，err 非空表示执行器报错（被拒绝、参数错误、执行失败）。
func (t *Tracer) ToolStart(agent, role, tool string) (call string, done func(exit int, timedOut bool, err error)) {
	call = "tool-" + strconv.FormatInt(t.seq.Add(1), 10)
	start := time.Now().UTC()
	t.send(func(x *traceTx) {
		parent := x.step(agent, start)
		x.upsert("tool:"+call, "tool", parent, agent, tool, start, map[string]any{"call": call, "role": role})
	})
	return call, func(exit int, timedOut bool, err error) {
		end := time.Now().UTC()
		t.send(func(x *traceTx) {
			attrs := map[string]any{"exit_code": exit, "ms": end.Sub(start).Milliseconds()}
			if timedOut {
				attrs["timed_out"] = true
			}
			if err != nil {
				attrs["error"] = err.Error()
			}
			id := x.upsert("tool:"+call, "tool", x.step(agent, start), agent, tool, start, nil)
			x.finish(id, end, attrs)
		})
	}
}

func (t *Tracer) send(op func(*traceTx)) {
	select {
	case t.ops <- op:
	default:
		t.Dropped.Add(1)
	}
}

func (t *Tracer) loop(events <-chan Event) {
	defer close(t.done)
	var last uint64
	for {
		var batch []func(*traceTx)
		select {
		case e, ok := <-events:
			if !ok {
				t.drainOps(batch)
				return
			}
			batch = append(batch, t.eventOp(e, &last))
		case op := <-t.ops:
			batch = append(batch, op)
		}
		// 把已经排着的一起放进一个事务，最多 512 条
	more:
		for len(batch) < 512 {
			select {
			case e, ok := <-events:
				if !ok {
					t.apply(batch)
					t.drainOps(nil)
					return
				}
				batch = append(batch, t.eventOp(e, &last))
			case op := <-t.ops:
				batch = append(batch, op)
			default:
				break more
			}
		}
		t.apply(batch)
	}
}

func (t *Tracer) drainOps(batch []func(*traceTx)) {
	for {
		select {
		case op := <-t.ops:
			batch = append(batch, op)
		default:
			t.apply(batch)
			return
		}
	}
}

func (t *Tracer) eventOp(e Event, last *uint64) func(*traceTx) {
	if *last != 0 && e.Seq > *last+1 {
		t.Dropped.Add(int64(e.Seq - *last - 1)) // 序号有空洞：订阅通道满时丢的
	}
	*last = e.Seq
	return func(x *traceTx) { x.event(e) }
}

func (t *Tracer) apply(batch []func(*traceTx)) {
	if len(batch) == 0 {
		return
	}
	tx, err := t.db.Begin()
	if err != nil {
		slog.Warn("任务树：开事务", "err", err)
		return
	}
	x := &traceTx{t: t, tx: tx}
	for _, op := range batch {
		op(x)
	}
	if x.err != nil {
		_ = tx.Rollback()
		slog.Warn("任务树：写库", "err", x.err)
		// 回滚以后内存里记的节点号可能指向没写进去的行，清掉重新建
		t.agents, t.steps, t.procs = map[string]int64{}, map[string]stepState{}, map[procKey]int64{}
		return
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("任务树：提交", "err", err)
	}
}

// traceTx 是一批写入；第一处出错后其余操作跳过。
type traceTx struct {
	t   *Tracer
	tx  *sql.Tx
	err error
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// upsert 按 key 建节点（已有就沿用），返回节点号。attrs 只在新建时写。
func (x *traceTx) upsert(key, kind string, parent int64, agent, name string, start time.Time, attrs map[string]any) int64 {
	if x.err != nil {
		return 0
	}
	var id int64
	err := x.tx.QueryRow("SELECT id FROM spans WHERE key = ?", key).Scan(&id)
	if err == nil {
		return id
	}
	if err != sql.ErrNoRows {
		x.err = err
		return 0
	}
	if attrs == nil {
		attrs = map[string]any{}
	}
	b, _ := json.Marshal(attrs)
	var p any
	if parent != 0 {
		p = parent
	}
	res, err := x.tx.Exec("INSERT INTO spans(parent, kind, key, agent, name, start, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)",
		p, kind, key, agent, name, ts(start), string(b))
	if err != nil {
		x.err = err
		return 0
	}
	id, x.err = res.LastInsertId()
	return id
}

// finish 写结束时间，把 attrs 合并进节点原有的属性。
func (x *traceTx) finish(id int64, end time.Time, attrs map[string]any) {
	if x.err != nil || id == 0 {
		return
	}
	var old string
	if err := x.tx.QueryRow("SELECT attrs FROM spans WHERE id = ?", id).Scan(&old); err != nil {
		x.err = err
		return
	}
	m := map[string]any{}
	_ = json.Unmarshal([]byte(old), &m)
	for k, v := range attrs {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	_, x.err = x.tx.Exec("UPDATE spans SET end = ?, attrs = ? WHERE id = ?", ts(end), string(b), id)
}

// agent 返回 Agent 的节点，第一次见到时按任务、父 Agent 挂好。
func (x *traceTx) agent(agent string, at time.Time) int64 {
	if id, ok := x.t.agents[agent]; ok {
		return id
	}
	var parent int64
	if x.t.lookup != nil {
		task, parentAgent, ok := x.t.lookup(agent)
		switch {
		case ok && task != "":
			parent = x.upsert("task:"+task, "task", 0, "", task, at, nil)
		case ok && parentAgent != "" && parentAgent != agent:
			parent = x.agent(parentAgent, at)
		}
	}
	id := x.upsert("agent:"+agent, "agent", parent, agent, agent, at, nil)
	if x.err == nil {
		x.t.agents[agent] = id
	}
	return id
}

// step 返回 Agent 当前的步骤节点（还没有模型调用时是第 0 步）。
func (x *traceTx) step(agent string, at time.Time) int64 {
	if s, ok := x.t.steps[agent]; ok {
		return s.id
	}
	return x.newStep(agent, 0, at, nil)
}

func (x *traceTx) newStep(agent string, n int, at time.Time, attrs map[string]any) int64 {
	parent := x.agent(agent, at)
	id := x.upsert("step:"+agent+":"+strconv.Itoa(n), "step", parent, agent, "步骤 "+strconv.Itoa(n), at, attrs)
	if x.err == nil {
		x.t.steps[agent] = stepState{id: id, n: n}
	}
	return id
}

func num(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), true
	case float64:
		return int64(n), true
	}
	return 0, false
}

// event 把一条事件挂到树上并存下来。
func (x *traceTx) event(e Event) {
	if x.err != nil {
		return
	}
	var span int64
	if e.Agent != "" {
		switch {
		case e.Kind == "llm.call":
			// 一次模型调用开一个新步骤，上一步在这时结束
			prev, had := x.t.steps[e.Agent]
			n := 1
			if had {
				n = prev.n + 1
				x.finish(prev.id, e.Time, nil)
			}
			span = x.newStep(e.Agent, n, e.Time, e.Data)
		case e.Kind == "tool.call" || e.Kind == "policy.deny":
			span = x.step(e.Agent, e.Time)
			if tool, _ := e.Data["tool"].(string); tool != "" {
				var id int64
				err := x.tx.QueryRow("SELECT id FROM spans WHERE agent = ? AND kind = 'tool' AND name = ? ORDER BY id DESC LIMIT 1",
					e.Agent, tool).Scan(&id)
				if err == nil {
					span = id
				}
			}
		case len(e.Kind) > 7 && e.Kind[:7] == "kernel.":
			span = x.kernel(e)
		default:
			span = x.step(e.Agent, e.Time)
		}
	}
	b, _ := json.Marshal(e.Data)
	if b == nil || string(b) == "null" {
		b = []byte("{}")
	}
	var s any
	if span != 0 {
		s = span
	}
	_, err := x.tx.Exec("INSERT OR IGNORE INTO events(seq, time, kind, agent, span, data) VALUES (?, ?, ?, ?, ?, ?)",
		int64(e.Seq), ts(e.Time), e.Kind, e.Agent, s, string(b))
	if err != nil {
		x.err = err
	}
}

// kernel 返回内核事件挂在哪个节点：exec 新开进程节点，其余事件挂在同一进程的节点上。
func (x *traceTx) kernel(e Event) int64 {
	pid, _ := num(e.Data["pid"])
	key := procKey{e.Agent, pid}
	parent := int64(0)
	if call, _ := e.Data["call"].(string); call != "" {
		parent = x.upsert("tool:"+call, "tool", x.step(e.Agent, e.Time), e.Agent, "", e.Time, map[string]any{"call": call})
	} else {
		parent = x.step(e.Agent, e.Time)
	}
	switch e.Kind {
	case "kernel.proc.exec":
		if old, ok := x.t.procs[key]; ok {
			// 同一进程再 exec：上一个映像结束，新映像挂在它下面（sh -c 'exec ...' 这类）
			x.finish(old, e.Time, map[string]any{"replaced_by_exec": true})
			parent = old
		}
		path, _ := e.Data["path"].(string)
		comm, _ := e.Data["comm"].(string)
		name := comm
		if path != "" {
			name = path
		}
		id := x.upsert(fmt.Sprintf("proc:%s:%d:%d", e.Agent, pid, e.Seq), "proc", parent, e.Agent, name, e.Time,
			map[string]any{"pid": pid, "comm": comm})
		if x.err == nil {
			x.t.procs[key] = id
		}
		return id
	case "kernel.proc.exit":
		if id, ok := x.t.procs[key]; ok {
			delete(x.t.procs, key)
			x.finish(id, e.Time, map[string]any{"exit_code": e.Data["exit_code"], "signal": e.Data["signal"]})
			return id
		}
	default:
		if id, ok := x.t.procs[key]; ok {
			return id
		}
	}
	return parent
}
