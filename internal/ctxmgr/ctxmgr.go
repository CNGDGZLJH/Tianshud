// Package ctxmgr 是上下文管理器（规划书第 6 章，“上下文即内存”）：
// 段相当于物理页，视图相当于页表；共享靠引用计数，派生靠写时复制，
// 拼 prompt 时按“越稳定越靠前”排序，让前缀缓存能命中。
//
// 负责人：安南。
// 骨架：段和视图的类型照代码 6.1；这里是只放内存的最小实现，
// 持久化（blobs/ 加 SQLite）、换出、压缩在第 2、3 周补上。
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
	System  Kind = iota // 系统提示：全局共享，几乎不变
	Shared              // 共享知识：任务说明、仓库概览、规范文档
	Role                // 角色说明（“你是 Coder”）：每个角色不同，放在共享段之后（6.4 节）
	Task                // 本任务的输入
	History             // 自己的对话历史
	ToolOut             // 工具结果（大的只放摘要和句柄）
	Summary             // 压缩产生的摘要
)

// Segment 是上下文的最小单位，内容不可变，ID 是内容的 SHA-256。
// 相同内容只存一份，多个视图引用它时 Refs 加一（类似共享页）。
type Segment struct {
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	Role    string `json:"role"`   // 拼成消息时的 role：system、user、assistant、tool
	Owner   string `json:"owner"`  // 创建者 Agent；共享段为空
	Tokens  int    `json:"tokens"` // 估计的 token 数
	Refs    int    `json:"refs"`   // 被多少个视图引用
	Taint   bool   `json:"taint"`  // 来自网页、工具输出等不可信来源（第 8 章）
	Content string `json:"-"`      // 正文；持久化以后冷的段只留在 blobs/<ID>
	seq     uint64 // 第一次出现的顺序，同一 Kind 内按它排序
}

// View 是一个 Agent 看到的上下文，相当于它的“页表”：一串段的引用。
// 每次修改产生新版本，旧版本保留，供检查点回滚（第 5 章）。
type View struct {
	Agent   string   `json:"agent"`
	Version int      `json:"version"`
	Refs    []string `json:"refs"`   // 段 ID
	Budget  int      `json:"budget"` // token 预算，超了触发压缩
}

// Message 是拼好的一条消息，格式和 OpenAI 的 messages 一致。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Compressor 是压缩策略的扩展点（算法 6.1）：换出、丢弃、摘要、重置。
type Compressor interface {
	Name() string
	// Fit 把视图压到预算以内，返回新版本的视图。
	Fit(m *Manager, v *View) (*View, error)
}

// Manager 管理全部段。并发安全。
type Manager struct {
	mu   sync.Mutex
	segs map[string]*Segment
	seq  uint64
}

// NewManager 新建一个只放内存的管理器。
func NewManager() *Manager { return &Manager{segs: map[string]*Segment{}} }

// Put 存一个段并返回它的 ID；内容相同的段只存一份。
func (m *Manager) Put(kind Kind, role, owner, content string) string {
	sum := sha256.Sum256([]byte(content))
	id := hex.EncodeToString(sum[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.segs[id]; !ok {
		m.seq++
		m.segs[id] = &Segment{ID: id, Kind: kind, Role: role, Owner: owner,
			Tokens: EstimateTokens(content), Content: content, seq: m.seq}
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

// Append 把段映射进视图，引用计数加一，返回新版本的视图（旧版本不变）。
func (m *Manager) Append(v *View, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	v := &View{Agent: child, Version: 1, Refs: append([]string(nil), parent.Refs...), Budget: parent.Budget}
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
	segs := make([]*Segment, 0, len(v.Refs))
	for _, id := range v.Refs {
		if s, ok := m.segs[id]; ok {
			segs = append(segs, s)
		}
	}
	sort.SliceStable(segs, func(i, j int) bool {
		if segs[i].Kind != segs[j].Kind {
			return segs[i].Kind < segs[j].Kind
		}
		return segs[i].seq < segs[j].seq
	})
	msgs := make([]Message, 0, len(segs))
	for _, s := range segs {
		msgs = append(msgs, Message{Role: s.Role, Content: s.Content})
	}
	return msgs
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
