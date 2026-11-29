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
type lane struct {
	backend      Backend
	maxInflight  int     // <=0 表示不限
	tokensPerMin float64 // <=0 表示不限
	kv           KVAdmission

	mu       sync.Mutex
	inflight int
	inTokens int64   // 正在推理的请求的预估 token 总数，给 KV 准入用
	bucket   float64 // 令牌桶里现有的 token 数
	last     time.Time
	waiting  waitHeap
	seq      uint64
	timer    *time.Timer
	now      func() time.Time
}

// waiter 是一个排队中的请求。
type waiter struct {
	priority int
	seq      uint64
	est      int64
	ready    chan struct{} // 放行时关闭
	granted  bool
	index    int // 在堆里的位置，-1 表示已出堆
}

func newLane(b Backend, maxInflight int, tokensPerMin int64, kv KVAdmission) *lane {
	l := &lane{backend: b, maxInflight: maxInflight, tokensPerMin: float64(tokensPerMin), kv: kv, now: time.Now}
	l.bucket = l.tokensPerMin // 开始时桶是满的
	l.last = l.now()
	return l
}

// acquire 排队直到放行，返回释放函数。ctx 取消时退出队列并返回 ctx 的错误。
func (l *lane) acquire(ctx context.Context, priority int, est int64) (func(actual int64), error) {
	w := &waiter{priority: priority, est: est, ready: make(chan struct{})}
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
			return nil, ctx.Err()
		}
		// 刚好在取消的同时被放行：照常把名额还回去
		l.release(est, est)
		return nil, ctx.Err()
	}
	var once sync.Once
	return func(actual int64) { once.Do(func() { l.release(est, actual) }) }, nil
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

// dispatchLocked 从队头开始放行，直到并发满了或者队头的 token 不够。调用方持锁。
func (l *lane) dispatchLocked() {
	l.refillLocked()
	for l.waiting.Len() > 0 {
		if l.maxInflight > 0 && l.inflight >= l.maxInflight {
			return
		}
		w := l.waiting[0]
		if l.kv != nil && l.inflight > 0 && !l.kv.Admit(l.backend.Name(), l.inTokens, w.est) {
			return // KV 准入的钩子（第 3 周），正在推理的请求结束后再试
		}
		if l.tokensPerMin > 0 {
			// 一个请求比整个桶还大时，等桶满了就放行，不让它永远等下去
			need := min(float64(w.est), l.tokensPerMin)
			if l.bucket < need {
				l.wakeLocked(time.Duration((need - l.bucket) / l.tokensPerMin * 60 * float64(time.Second)))
				return
			}
			l.bucket -= float64(w.est)
		}
		heap.Pop(&l.waiting)
		w.granted = true
		l.inflight++
		l.inTokens += w.est
		close(w.ready)
	}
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

func (h waitHeap) Len() int { return len(h) }
func (h waitHeap) Less(i, j int) bool {
	if h[i].priority != h[j].priority {
		return h[i].priority > h[j].priority
	}
	return h[i].seq < h[j].seq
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
