package gateway

import (
	"container/heap"
	"context"
	"sync"
	"time"
)

// lane 是一个后端的排队通道（4.6 节第 1、2 条）：
// 最大并发 maxInflight，令牌桶按每分钟 tokensPerMin 个 token 匀速补充，
// 等待的请求按 Agent 优先级从高到低出队，同优先级先来先发。
//
// 出队是严格按优先级的：队头放不下时后面的也不发（不插队），
// 免得低优先级的小请求一直把令牌抢走、让关键路径上的大请求饿死。
//
// 缓存亲和（6.6 节）：affWindow>0 时，和队头优先级相差不到 affWindow 的请求里，
// 优先发前缀指纹是这个后端最近服务过的（越近越先），因为它的前缀还在后端的 KV 缓存里。
// 被亲和请求越过的队头记一次，越过 maxAffinitySkips 次以后不再越过它，保证不饿死。
type lane struct {
	backend      Backend
	maxInflight  int     // <=0 表示不限
	tokensPerMin float64 // <=0 表示不限
	kv           KVAdmission
	affWindow    int // 缓存亲和的优先级窗口，<=0 关闭

	mu       sync.Mutex
	inflight int
	inTokens int64   // 正在推理的请求的预估 token 总数，给 KV 准入用
	bucket   float64 // 令牌桶里现有的 token 数
	last     time.Time
	waiting  waitHeap
	seq      uint64
	timer    *time.Timer
	now      func() time.Time
	recent   []string  // 最近放行的前缀指纹，最近的在前，最多 recentFingerprints 个
	stats    LaneStats // 亲和的统计，给实验和 tsctl 看
}

// recentFingerprints 是每个后端记住的最近指纹数。vLLM 的前缀缓存按 LRU 淘汰，
// 太久以前的指纹多半已经被挤掉，记多了反而会把请求引到冷前缀上。
const recentFingerprints = 8

// maxAffinitySkips 是一个队头最多被亲和请求越过的次数。
const maxAffinitySkips = 4

// LaneStats 是一个后端的出队统计。
type LaneStats struct {
	Dispatched int `json:"dispatched"` // 放行的请求数
	Warm       int `json:"warm"`       // 放行时指纹在最近服务过的指纹里（前缀多半还在缓存里）
	Jumped     int `json:"jumped"`     // 因为亲和越过了更早或优先级更高的队头
}

// grant 描述一次放行：指纹是不是热的、有没有因为亲和插队。
type grant struct {
	Warm, Jumped bool
}

// waiter 是一个排队中的请求。
type waiter struct {
	priority int
	seq      uint64
	est      int64
	fp       string        // 前缀指纹，空表示不参与亲和
	ready    chan struct{} // 放行时关闭
	granted  bool
	info     grant
	skipped  int // 被亲和请求越过的次数
	index    int // 在堆里的位置，-1 表示已出堆
}

func newLane(b Backend, maxInflight int, tokensPerMin int64, kv KVAdmission, affWindow int) *lane {
	l := &lane{backend: b, maxInflight: maxInflight, tokensPerMin: float64(tokensPerMin), kv: kv, affWindow: affWindow,
		now: time.Now}
	l.bucket = l.tokensPerMin // 开始时桶是满的
	l.last = l.now()
	return l
}

// acquire 排队直到放行，返回释放函数和放行信息。fp 是请求的前缀指纹（可以为空）。
// ctx 取消时退出队列并返回 ctx 的错误。
func (l *lane) acquire(ctx context.Context, priority int, est int64, fp string) (func(actual int64), grant, error) {
	w := &waiter{priority: priority, est: est, fp: fp, ready: make(chan struct{})}
	l.mu.Lock()
	l.seq++
	w.seq = l.seq
	heap.Push(&l.waiting, w)
	l.dispatchLocked()
	l.mu.Unlock()

	select {
	case <-w.ready:
	case <-ctx.Done():
		l.mu.Lock()
		granted := w.granted
		if !granted {
			heap.Remove(&l.waiting, w.index)
			l.dispatchLocked() // 队头走了，后面的可能放得下了
		}
		l.mu.Unlock()
		if !granted {
			return nil, grant{}, ctx.Err()
		}
		// 刚好在取消的同时被放行：照常把名额还回去
		l.release(est, est)
		return nil, grant{}, ctx.Err()
	}
	var once sync.Once
	return func(actual int64) { once.Do(func() { l.release(est, actual) }) }, w.info, nil
}

// release 归还并发名额。actual 是后端实际报告的 token 数，
// 和排队时的预估 est 的差额从桶里补扣（或退回），所以桶可以暂时是负的。
func (l *lane) release(est, actual int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inflight--
	l.inTokens -= est
	if l.tokensPerMin > 0 {
		l.refillLocked()
		l.bucket -= float64(actual - est)
		if l.bucket > l.tokensPerMin {
			l.bucket = l.tokensPerMin
		}
	}
	l.dispatchLocked()
}

// queued 返回排队中的请求数。
func (l *lane) queued() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting.Len()
}

// load 返回排队和正在推理的请求数，选实例时用。
func (l *lane) load() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting.Len() + l.inflight
}

// warmth 返回指纹在最近服务过的指纹里的位置（0 最近），不在里面返回 -1。
func (l *lane) warmth(fp string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.warmthLocked(fp)
}

func (l *lane) warmthLocked(fp string) int {
	if fp == "" {
		return -1
	}
	for i, f := range l.recent {
		if f == fp {
			return i
		}
	}
	return -1
}

// statsSnapshot 返回出队统计的副本。
func (l *lane) statsSnapshot() LaneStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stats
}

// pickLocked 选下一个要放行的请求：默认是队头；开了亲和时，在优先级窗口内挑指纹最热的。调用方持锁。
func (l *lane) pickLocked() *waiter {
	head := l.waiting[0]
	if l.affWindow <= 0 || len(l.recent) == 0 || head.skipped >= maxAffinitySkips {
		return head
	}
	best, bestWarm := head, l.warmthLocked(head.fp)
	if bestWarm == 0 {
		return head
	}
	for _, w := range l.waiting {
		if head.priority-w.priority >= l.affWindow {
			continue
		}
		r := l.warmthLocked(w.fp)
		if r < 0 {
			continue
		}
		if bestWarm < 0 || r < bestWarm || (r == bestWarm && l.waiting.before(w, best)) {
			best, bestWarm = w, r
		}
	}
	return best
}

// rememberLocked 把刚放行的指纹放到最近列表的最前面。调用方持锁。
func (l *lane) rememberLocked(fp string) {
	if fp == "" {
		return
	}
	if i := l.warmthLocked(fp); i >= 0 {
		l.recent = append(l.recent[:i], l.recent[i+1:]...)
	}
	l.recent = append([]string{fp}, l.recent...)
	if len(l.recent) > recentFingerprints {
		l.recent = l.recent[:recentFingerprints]
	}
}

func (l *lane) refillLocked() {
	now := l.now()
	if l.tokensPerMin > 0 {
		l.bucket += now.Sub(l.last).Seconds() * l.tokensPerMin / 60
		if l.bucket > l.tokensPerMin {
			l.bucket = l.tokensPerMin
		}
	}
	l.last = now
}

// dispatchLocked 从队头开始放行，直到并发满了或者要发的请求放不下。调用方持锁。
// 开了亲和时要发的是 pickLocked 挑的请求；它放不下就退回队头，亲和不能让队头多等。
func (l *lane) dispatchLocked() {
	l.refillLocked()
	for l.waiting.Len() > 0 {
		if l.maxInflight > 0 && l.inflight >= l.maxInflight {
			return
		}
		head := l.waiting[0]
		w := l.pickLocked()
		if w != head && !l.fitsLocked(w) {
			w = head
		}
		if !l.fitsLocked(w) {
			if l.tokensPerMin > 0 && l.bucket < min(float64(w.est), l.tokensPerMin) {
				need := min(float64(w.est), l.tokensPerMin)
				l.wakeLocked(time.Duration((need - l.bucket) / l.tokensPerMin * 60 * float64(time.Second)))
			}
			return // KV 准入不够时，正在推理的请求结束（release）后再试
		}
		if l.tokensPerMin > 0 {
			l.bucket -= float64(w.est)
		}
		heap.Remove(&l.waiting, w.index)
		w.info = grant{Warm: l.warmthLocked(w.fp) >= 0, Jumped: w != head}
		if w.info.Jumped {
			head.skipped++
			l.stats.Jumped++
		}
		if w.info.Warm {
			l.stats.Warm++
		}
		l.stats.Dispatched++
		l.rememberLocked(w.fp)
		w.granted = true
		l.inflight++
		l.inTokens += w.est
		close(w.ready)
	}
}

// fitsLocked 判断 w 现在能不能发：KV 准入（4.6 节第 3 条）和令牌桶。调用方持锁。
func (l *lane) fitsLocked(w *waiter) bool {
	if l.kv != nil && l.inflight > 0 && !l.kv.Admit(l.backend.Name(), l.inTokens, w.est) {
		return false
	}
	// 一个请求比整个桶还大时，等桶满了就放行，不让它永远等下去
	return l.tokensPerMin <= 0 || l.bucket >= min(float64(w.est), l.tokensPerMin)
}

// wakeLocked 安排 d 以后再试一次出队（令牌补够了）。已经安排过就不重复安排。
func (l *lane) wakeLocked(d time.Duration) {
	if l.timer != nil {
		return
	}
	if d < time.Millisecond {
		d = time.Millisecond
	}
	l.timer = time.AfterFunc(d, func() {
		l.mu.Lock()
		l.timer = nil
		l.dispatchLocked()
		l.mu.Unlock()
	})
}

// waitHeap 是按优先级从高到低、同优先级按到达顺序排列的堆。
type waitHeap []*waiter

func (h waitHeap) Len() int           { return len(h) }
func (h waitHeap) Less(i, j int) bool { return h.before(h[i], h[j]) }

// before 是出队的基本顺序：优先级高的先，同优先级先来的先。
func (waitHeap) before(a, b *waiter) bool {
	if a.priority != b.priority {
		return a.priority > b.priority
	}
	return a.seq < b.seq
}
func (h waitHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *waitHeap) Push(x any) {
	w := x.(*waiter)
	w.index = len(*h)
	*h = append(*h, w)
}
func (h *waitHeap) Pop() any {
	old := *h
	n := len(old)
	w := old[n-1]
	old[n-1] = nil
	w.index = -1
	*h = old[:n-1]
	return w
}
