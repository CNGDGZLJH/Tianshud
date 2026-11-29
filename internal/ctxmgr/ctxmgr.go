// Package ctxmgr 是上下文管理器（规划书第 6 章，“上下文即内存”）：
// 段相当于物理页，视图相当于页表；共享靠引用计数，派生靠写时复制，
// 拼 prompt 时按“越稳定越靠前”排序，让前缀缓存能命中。
//
// 负责人：安南。
// 类型和 Fork、Assemble 照规划书代码 6.1；这里是只放内存的最小实现，
// 持久化（blobs/ 加 SQLite）、换出、压缩按 6.9 节的步骤补上。
package ctxmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
)

// Kind 决定段在 prompt 里的位置：越稳定（越少变化、越多 Agent 共享）越靠前。
type Kind int

const (
	System  Kind = iota // 系统提示、角色说明：全局共享，几乎不变
	Shared              // 共享知识：任务说明、仓库概览、规范文档
	Task                // 本任务的输入
	History             // 自己的对话历史
	ToolOut             // 工具结果（大的只放摘要和句柄）
	Summary             // 压缩产生的摘要
)

// Segment 是上下文的最小单位，内容不可变，ID 是内容的 SHA-256。
// 相同内容只存一份，多个视图引用它时 Refs 加一（类似共享页）。
type Segment struct {
	ID     string
	Kind   Kind
	Owner  string // 创建者 Agent；共享段为空
	Tokens int
	Refs   int
	Taint  bool   // 来自网页、工具输出等不可信来源（第 8 章）
	Blob   string // 内容存在 blobs/<ID>，内存里只放热的

	role string // 拼成消息时的 role（system、user、assistant）
	seq  uint64 // 创建顺序，同一 Kind 内按它排序
}

// View 是一个 Agent 看到的上下文，相当于它的“页表”：一串段的引用。
// 每次修改产生新版本，旧版本保留，供检查点回滚（第 5 章）。
type View struct {
	Agent   string
	Version int
	Refs    []string // 段 ID，按 Assemble 的规则排序
	Budget  int      // token 预算，超了触发压缩
}

// Manager 管理全部段。并发安全。
type Manager struct {
	mu    sync.Mutex
	segs  map[string]*Segment
	seq   uint64
	views map[string]*View // 每个 Agent 当前的视图，ViewOf、AppendTo 用
}

// Message 是拼好的一条消息（OpenAI messages 格式）。
type Message struct{ Role, Content string }

// NewManager 新建一个只放内存的管理器。
func NewManager() *Manager {
	return &Manager{segs: map[string]*Segment{}, views: map[string]*View{}}
}

// Put 新建一个段并返回段 ID；内容相同的段只存一份。role 是拼成消息时的角色。
func (m *Manager) Put(kind Kind, role, owner, content string) string {
	sum := sha256.Sum256([]byte(content))
	id := hex.EncodeToString(sum[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.segs[id]; !ok {
		m.seq++
		m.segs[id] = &Segment{ID: id, Kind: kind, Owner: owner, Tokens: EstimateTokens(content),
			Blob: content, role: role, seq: m.seq}
	}
	return id
}

// Get 返回段的副本。
func (m *Manager) Get(id string) (Segment, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.segs[id]
	if !ok {
		return Segment{}, false
	}
	return *s, true
}

// Len 返回存了多少个不同的段。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.segs)
}

// NewView 给 Agent 建一个空视图。
func (m *Manager) NewView(agent string, budget int) *View {
	return &View{Agent: agent, Version: 1, Budget: budget}
}

// Append 把段追加进视图，引用计数加一，返回新版本的视图（旧版本不变）。
func (m *Manager) Append(v *View, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendLocked(v, ids...)
}

// ViewOf 返回 Agent 当前的视图；还没有时返回一个空视图（预算 0 表示不限）。
// 模型调用（POST /v1/agents/{id}/llm）按它拼 prompt。
func (m *Manager) ViewOf(agent string) *View {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.views[agent]; ok {
		return v
	}
	return m.NewView(agent, 0)
}

// AppendTo 把段追加进 Agent 当前的视图，新版本成为当前视图。
func (m *Manager) AppendTo(agent string, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.views[agent]
	if !ok {
		cur = m.NewView(agent, 0)
	}
	nv, err := m.appendLocked(cur, ids...)
	if err != nil {
		return nil, err
	}
	m.views[agent] = nv
	return nv, nil
}

// InView 判断段是否在 Agent 当前的视图里（6.7 节：段的读权限跟着视图走）。
func (m *Manager) InView(agent, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.views[agent]; ok {
		for _, r := range v.Refs {
			if r == id {
				return true
			}
		}
	}
	return false
}

// Role 返回段拼成消息时的角色（system、user、assistant、tool）。
func (s Segment) Role() string { return s.role }

// appendLocked 是 Append 的实现。调用方持锁。
func (m *Manager) appendLocked(v *View, ids ...string) (*View, error) {
	for _, id := range ids {
		if _, ok := m.segs[id]; !ok {
			return nil, fmt.Errorf("ctxmgr: 段 %s 不存在", id)
		}
	}
	nv := &View{Agent: v.Agent, Version: v.Version + 1, Budget: v.Budget,
		Refs: append(append([]string(nil), v.Refs...), ids...)}
	for _, id := range ids {
		m.segs[id].Refs++
	}
	return nv, nil
}

// Fork 派生子 Agent 的视图：只复制引用，不复制内容（写时复制）。
func (m *Manager) Fork(parent *View, child string) *View {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := &View{Agent: child, Refs: append([]string(nil), parent.Refs...), Budget: parent.Budget}
	for _, id := range v.Refs {
		m.segs[id].Refs++
	}
	return v
}

// Assemble 把视图拼成发给模型的消息。排序规则：先按 Kind（稳定的在前），
// 同一 Kind 内按段第一次出现的时间。这样所有 Agent 的 prompt 都以相同的
// System、Shared 段开头，推理引擎的前缀缓存能命中。
func (m *Manager) Assemble(v *View) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	refs := m.sortStable(v.Refs)
	msgs := make([]Message, 0, len(refs))
	for _, id := range refs {
		msgs = append(msgs, m.render(m.segs[id]))
	}
	return msgs
}

// sortStable 按 Kind 升序、同 Kind 内按创建顺序升序排列段 ID，跳过不存在的段。调用方持锁。
func (m *Manager) sortStable(refs []string) []string {
	out := make([]string, 0, len(refs))
	for _, id := range refs {
		if _, ok := m.segs[id]; ok {
			out = append(out, id)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := m.segs[out[i]], m.segs[out[j]]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.seq < b.seq
	})
	return out
}

// render 把段变成一条消息。调用方持锁。
func (m *Manager) render(s *Segment) Message {
	return Message{Role: s.role, Content: s.Blob}
}

// Tokens 返回视图的估计 token 数。
func (m *Manager) Tokens(v *View) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, id := range v.Refs {
		if s, ok := m.segs[id]; ok {
			n += s.Tokens
		}
	}
	return n
}

// EstimateTokens 粗略估计 token 数：中文按字，其余按 4 字符一个（和 tools/mock_llm.py 一致）。
func EstimateTokens(s string) int {
	var n float64
	for _, r := range s {
		if r > 127 {
			n++
		} else {
			n += 0.25
		}
	}
	if n < 1 {
		return 1
	}
	return int(n)
}

// Compressor 是压缩策略的扩展点（2.7 节；算法 6.1 的换出、丢弃、摘要、重置）。
type Compressor interface {
	Name() string
	// Fit 把视图压到预算以内，返回新版本的视图。
	Fit(m *Manager, v *View) (*View, error)
}
