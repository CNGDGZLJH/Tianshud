// Package ctxmgr 是上下文管理器（规划书第 6 章，“上下文即内存”）：
// 段相当于物理页，视图相当于页表；共享靠引用计数，派生靠写时复制，
// 拼 prompt 时按“越稳定越靠前”排序，让前缀缓存能命中。
//
// 负责人：安南。
//
// 正文和段分两层（docs/decisions.md 2026-12-03）：
//   - 正文（blob）按内容的 SHA-256 去重，存在 blobs/<哈希>，同样的内容只存一份；
//   - 段 = 正文 + 元数据（Kind、角色、所有者、Taint），段 ID 是这几样合起来的 SHA-256。
//     同一段内容被两个 Agent 当作各自的历史写入时是两个段、一份正文，所有者不会串。
//
// 持久化（Open）：段的元数据、引用计数和视图的每个版本进 SQLite（ctx.db），
// 正文进 blobs/；NewManager 得到只放内存的管理器（测试、没有数据目录时用）。
package ctxmgr

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"sync"
	"time"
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

// stableKind 为真的 Kind 在所有 Agent 里按段的创建顺序排，保证共享前缀逐 token 相同；
// 其余（历史、工具结果、摘要）合成一组，按在视图里出现的位置排，保持对话的先后：
// 工具结果要紧跟在调用它的那条回复后面，摘要要在它替换的那段历史的位置上。
func stableKind(k Kind) bool { return k <= Task }

// group 是排序用的组：稳定的 Kind 各自一组，其余合成一组排在最后。
func group(k Kind) Kind {
	if stableKind(k) {
		return k
	}
	return History
}

// Segment 是上下文的最小单位，内容不可变。
// 正文按 SHA-256 只存一份；多个视图引用同一个段时 Refs 加一（类似共享页）。
type Segment struct {
	ID     string
	Kind   Kind
	Owner  string // 创建者 Agent；共享段为空
	Tokens int
	Refs   int    // 当前视图里的引用次数，加上引用它的存根个数
	Taint  bool   // 来自网页、工具输出等不可信来源（第 8 章）
	Blob   string // 正文；持久化时存在 blobs/<BlobID>，内存里只放热的
	BlobID string // 正文的 SHA-256
	Full   string // 存根段指向的完整段（6.5 节换出）；普通段为空

	role    string    // 拼成消息时的 role（system、user、assistant、tool）
	seq     uint64    // 创建顺序，稳定的 Kind 内按它排序
	unrefAt time.Time // 引用计数降到 0 的时刻，回收时看它过了宽限期没有
}

// Role 返回段拼成消息时的角色（system、user、assistant、tool）。
func (s Segment) Role() string { return s.role }

// View 是一个 Agent 看到的上下文，相当于它的“页表”：一串段的引用。
// 每次修改产生新版本，旧版本保留（持久化时在 view_versions 表），供检查点回滚（第 5 章）。
type View struct {
	Agent   string
	Version int
	Refs    []string // 段 ID，按追加的先后；拼 prompt 时由 Assemble 排序
	Budget  int      // token 预算，超了触发压缩；0 表示不限
}

// Message 是拼好的一条消息（OpenAI messages 格式）。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Manager 管理全部段和每个 Agent 的当前视图。并发安全。
type Manager struct {
	grants map[string]map[string]bool
	mu     sync.Mutex
	segs   map[string]*Segment
	seq    uint64
	views  map[string]*View   // 每个 Agent 当前的视图
	hist   map[string][]*View // 只放内存时保留的旧版本；持久化时旧版本在 view_versions 表

	// Policy 是上下文管理的开关（E2 消融实验用）；DefaultBudget 是新视图的 token 预算，0 表示不限。
	// 都在开始服务前设好，之后不改。
	Policy        Policy
	DefaultBudget int

	db      *sql.DB // nil 表示只放内存
	blobDir string
	stopGC  chan struct{}
	gcDone  chan struct{}
	now     func() time.Time
}

// NewManager 新建一个只放内存的管理器。
func NewManager() *Manager {
	return &Manager{grants: map[string]map[string]bool{}, segs: map[string]*Segment{}, views: map[string]*View{}, hist: map[string][]*View{}, now: time.Now}
}

// BlobHash 返回正文的 SHA-256（十六进制）。
func BlobHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// SegmentID 由正文哈希和元数据算出段 ID：元数据相同、正文相同的段只有一个。
func SegmentID(kind Kind, role, owner string, taint bool, blobID string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "seg\x00%d\x00%s\x00%s\x00%t\x00%s", kind, role, owner, taint, blobID))
	return hex.EncodeToString(sum[:])
}

// Put 新建一个段并返回段 ID；元数据和正文都相同的段只存一份。role 是拼成消息时的角色。
func (m *Manager) Put(kind Kind, role, owner, content string) string {
	return m.PutTaint(kind, role, owner, content, false)
}

// PutTaint 同 Put，并标记段是否来自不可信来源。
func (m *Manager) PutTaint(kind Kind, role, owner, content string, taint bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putLocked(kind, role, owner, content, taint, "")
}

// putLocked 是 Put 的实现，full 非空时新建的是指向它的存根。调用方持锁。
func (m *Manager) putLocked(kind Kind, role, owner, content string, taint bool, full string) string {
	blobID := BlobHash(content)
	id := SegmentID(kind, role, owner, taint, blobID)
	if _, ok := m.segs[id]; ok {
		return id
	}
	if (kind == System || kind == Shared) && volatile.MatchString(content) {
		slog.Warn("稳定前缀里的段含有时间戳或随机 ID，会让前缀缓存失效（6.4 节）", "kind", kind, "owner", owner)
	}
	m.seq++
	s := &Segment{ID: id, Kind: kind, Owner: owner, Tokens: EstimateTokens(content), Taint: taint,
		Blob: content, BlobID: blobID, Full: full, role: role, seq: m.seq, unrefAt: m.now()}
	m.segs[id] = s
	if full != "" {
		m.refLocked(full, 1) // 存根活着，完整段就不能回收
	}
	if err := m.saveSegment(s); err != nil {
		slog.Error("上下文段落盘失败，只留在内存里", "seg", id, "err", err)
	}
	return id
}

// volatile 匹配不该出现在稳定前缀里的易变内容：时间戳、UUID。
var volatile = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// Get 返回段的副本（正文不在内存时从 blobs/ 读回）。
func (m *Manager) Get(id string) (Segment, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.segs[id]
	if !ok {
		return Segment{}, false
	}
	m.loadBlob(s)
	return *s, true
}

// Len 返回存了多少个不同的段。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.segs)
}

// Blobs 返回存了多少份不同的正文。
func (m *Manager) Blobs() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	for _, s := range m.segs {
		seen[s.BlobID] = true
	}
	return len(seen)
}

// NewView 给 Agent 建一个空视图（不成为当前视图）。
func (m *Manager) NewView(agent string, budget int) *View {
	return &View{Agent: agent, Version: 1, Budget: budget}
}

// Append 把段追加进视图，引用计数加一，返回新版本的视图（旧版本不变）。
// 只改传进来的视图，不改 Agent 的当前视图；改当前视图用 AppendTo、Map。
func (m *Manager) Append(v *View, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendLocked(v, ids...)
}

// ViewOf 返回 Agent 当前视图的副本；还没有时返回一个空视图（预算 0 表示不限）。
// 模型调用（POST /v1/agents/{id}/llm）按它拼 prompt。
func (m *Manager) ViewOf(agent string) *View {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyView(m.currentLocked(agent))
}

func copyView(v *View) *View {
	c := *v
	c.Refs = append([]string(nil), v.Refs...)
	return &c
}

// currentLocked 返回 Agent 当前的视图，没有时返回一个空视图（不登记）。调用方持锁。
func (m *Manager) currentLocked(agent string) *View {
	if v, ok := m.views[agent]; ok {
		return v
	}
	return &View{Agent: agent, Budget: m.DefaultBudget}
}

// AppendTo 把段追加进 Agent 当前的视图，新版本成为当前视图。
func (m *Manager) AppendTo(agent string, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	nv, err := m.appendLocked(m.currentLocked(agent), ids...)
	if err != nil {
		return nil, err
	}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}

// Map 把段句柄（自己建的段、工具结果、别人发来的段）映射进 Agent 的当前视图（7.2 节）。
// System、Shared、Task 段在视图里已经有了就不重复映射（同一份 issue 被转发几次只占一份）；
// 历史和工具结果照样追加，因为同样的话说两次、同样的输出出现两次，在对话里是两回事。
// 能不能映射（所有者、授权）由调用方检查。
func (m *Manager) Map(agent string, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.currentLocked(agent)
	have := map[string]bool{}
	for _, id := range cur.Refs {
		have[id] = true
	}
	var add []string
	for _, id := range ids {
		if s := m.segs[id]; s != nil && stableKind(s.Kind) {
			if have[id] {
				continue
			}
			have[id] = true
		}
		add = append(add, id)
	}
	nv, err := m.appendLocked(cur, add...)
	if err != nil {
		return nil, err
	}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}

// Unmap 把段从 Agent 的当前视图里去掉（每个 ID 去掉全部出现），引用计数相应减少。
func (m *Manager) Unmap(agent string, ids ...string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.currentLocked(agent)
	drop := map[string]bool{}
	for _, id := range ids {
		drop[id] = true
	}
	nv := &View{Agent: agent, Version: cur.Version + 1, Budget: cur.Budget}
	for _, id := range cur.Refs {
		if drop[id] {
			m.refLocked(id, -1)
		} else {
			nv.Refs = append(nv.Refs, id)
		}
	}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}

// SetBudget 设 Agent 当前视图的 token 预算，产生新版本。
func (m *Manager) SetBudget(agent string, budget int) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.currentLocked(agent)
	nv := &View{Agent: agent, Version: cur.Version + 1, Budget: budget, Refs: append([]string(nil), cur.Refs...)}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}

// InView 判断段是否在 Agent 当前的视图里（6.7 节：段的读权限跟着视图走）。
func (m *Manager) InView(agent string, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inViewLocked(agent, id)
}

func (m *Manager) inViewLocked(agent, id string) bool {
	if v, ok := m.views[agent]; ok {
		for _, r := range v.Refs {
			if r == id {
				return true
			}
		}
	}
	return false
}

// MayRead 判断 Agent 能不能读段的正文：段在它的视图里，或者是它视图里某个存根换出的完整段。
func (m *Manager) MayRead(agent, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.views[agent]
	if !ok {
		return false
	}
	for _, r := range v.Refs {
		if r == id {
			return true
		}
		if s := m.segs[r]; s != nil && s.Full == id {
			return true
		}
	}
	return false
}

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
		m.refLocked(id, 1)
	}
	return nv, nil
}

// refLocked 调整引用计数；降到 0 时记下时刻，过了宽限期才回收。调用方持锁。
func (m *Manager) refLocked(id string, d int) {
	s, ok := m.segs[id]
	if !ok {
		return
	}
	s.Refs += d
	if s.Refs < 0 {
		s.Refs = 0
	}
	if s.Refs == 0 {
		s.unrefAt = m.now()
	}
	m.dirty(s)
}

// Fork 派生子 Agent 的视图：只复制引用，不复制内容（写时复制）。返回的视图不登记为当前视图。
func (m *Manager) Fork(parent *View, child string) *View {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := &View{Agent: child, Version: 1, Refs: append([]string(nil), parent.Refs...), Budget: parent.Budget}
	for _, id := range v.Refs {
		m.refLocked(id, 1)
	}
	return v
}

// ForkTo 把父 Agent 当前的视图派生给子 Agent：子视图 = 父视图的引用 + 子 Agent 已有的引用
// （子进程起来以后可能抢在这之前写了几段，接在后面，不丢）。只复制引用，不复制正文。
func (m *Manager) ForkTo(parent, child string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.currentLocked(parent)
	old := m.currentLocked(child)
	budget := old.Budget
	if budget == 0 {
		budget = p.Budget
	}
	nv := &View{Agent: child, Version: old.Version + 1, Budget: budget,
		Refs: append(append([]string(nil), p.Refs...), old.Refs...)}
	for _, id := range p.Refs {
		m.refLocked(id, 1)
	}
	if err := m.installLocked(nv); err != nil {
		return nil, err
	}
	return copyView(nv), nil
}

// Release 释放 Agent 的当前视图（Agent 退出时调用），视图里的段引用计数减一。
// 旧版本仍留在 view_versions 里，但不再占着段。
func (m *Manager) Release(agent string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.views[agent]
	if !ok {
		return nil
	}
	for _, id := range cur.Refs {
		m.refLocked(id, -1)
	}
	nv := &View{Agent: agent, Version: cur.Version + 1, Budget: cur.Budget}
	// 空视图留着当当前视图，版本号接着往下编，以后同名 Agent 再用不会和旧版本撞号
	return m.installLocked(nv)
}

// installLocked 让新版本成为当前视图，并把版本和变了的引用计数落盘。调用方持锁。
func (m *Manager) installLocked(nv *View) error {
	if err := m.saveVersion(nv); err != nil {
		return fmt.Errorf("ctxmgr: 保存视图版本: %w", err)
	}
	m.views[nv.Agent] = nv
	return nil
}

// Order 返回视图里的段按拼 prompt 的顺序排好的 ID（稳定前缀在前），网关算前缀指纹也用它。
func (m *Manager) Order(v *View) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sortStable(v.Refs)
}

// Assemble 把视图拼成发给模型的消息。排序规则（6.4 节）：先按 Kind（稳定的在前）；
// System、Shared、Task 内按段的创建先后，这样所有 Agent 的 prompt 都以相同的段开头，
// 推理引擎的前缀缓存能命中；历史、工具结果、摘要合在一起按在视图里的先后，保持对话顺序。
func (m *Manager) Assemble(v *View) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	refs := m.sortStable(v.Refs)
	msgs := make([]Message, 0, len(refs))
	for _, id := range refs {
		s := m.segs[id]
		m.loadBlob(s)
		msgs = append(msgs, Message{Role: s.role, Content: s.Blob})
	}
	return msgs
}

// sortStable 按上面的规则排列段 ID，跳过不存在的段。Policy.NaiveOrder 时按视图里的先后（框架默认，
// E2 的对照）。调用方持锁。
func (m *Manager) sortStable(refs []string) []string {
	type item struct {
		id  string
		pos int
	}
	items := make([]item, 0, len(refs))
	for i, id := range refs {
		if _, ok := m.segs[id]; ok {
			items = append(items, item{id, i})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := m.segs[items[i].id], m.segs[items[j].id]
		if m.Policy.NaiveOrder {
			return items[i].pos < items[j].pos
		}
		if group(a.Kind) != group(b.Kind) {
			return group(a.Kind) < group(b.Kind)
		}
		if stableKind(a.Kind) {
			return a.seq < b.seq
		}
		return items[i].pos < items[j].pos
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.id
	}
	return out
}

// Tokens 返回视图的估计 token 数。
func (m *Manager) Tokens(v *View) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokensLocked(v.Refs)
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

// Grant 授权接收方映射句柄。段正文仍由同一份 Segment 保存。
func (m *Manager) Grant(agent string, refs []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.grants[agent] == nil {
		m.grants[agent] = map[string]bool{}
	}
	for _, id := range refs {
		m.grants[agent][id] = true
	}
}
func (m *Manager) MayMap(agent, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.segs[id]
	return s != nil && (s.Owner == agent || s.Owner == "" || m.grants[agent][id])
}
