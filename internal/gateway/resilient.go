package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// HTTPError 是后端回了非 2xx 状态码。
type HTTPError struct {
	Backend string
	Status  int
	Body    string // 响应正文的开头
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("gateway: 后端 %s 返回 %d: %.200s", e.Backend, e.Status, e.Body)
}

// ErrCircuitOpen 是后端正在熔断、又没有备用后端时的错误。
var ErrCircuitOpen = errors.New("gateway: 后端熔断中")

// Resilient 给后端加上规划书 5.4 节「模型 API 出错」一行的处理：
// HTTP 429、5xx、超时和连接错误按指数退避重试（默认 3 次：0.5、1、2 秒）；
// 重试用尽算一次失败，熔断这个后端 Cooldown（默认 30 秒）。熔断期间请求直接交给 Fallback（有的话），
// 没有备用后端就立即返回 ErrCircuitOpen，不再打到出故障的后端上。熔断按后端，不影响别的后端。
type Resilient struct {
	Backend  Backend
	Fallback Backend       // 备用后端，可以为空；用它自己的模型名
	Retries  int           // 重试次数，<0 不重试，0 取默认 3
	Base     time.Duration // 第一次退避，默认 500ms，之后每次翻倍
	Cooldown time.Duration // 熔断时长，默认 30 秒

	Sleep func(ctx context.Context, d time.Duration) error // 测试替换；默认真的等
	Now   func() time.Time                                 // 测试替换

	mu        sync.Mutex
	openUntil time.Time
	retried   int64 // 统计：重试了几次
	tripped   int64 // 统计：熔断了几次
	diverted  int64 // 统计：交给备用后端几次
}

func (r *Resilient) Name() string { return r.Backend.Name() }

// Stats 返回重试、熔断、转备用的次数。
func (r *Resilient) Stats() (retried, tripped, diverted int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.retried, r.tripped, r.diverted
}

func (r *Resilient) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Resilient) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Open 说明这个后端此刻是否在熔断。
func (r *Resilient) Open() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now().Before(r.openUntil)
}

func (r *Resilient) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if r.Open() {
		return r.divert(ctx, req, fmt.Errorf("%w：%s", ErrCircuitOpen, r.Name()))
	}
	retries, base := r.Retries, r.Base
	if retries == 0 {
		retries = 3
	}
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	var err error
	for attempt := 0; ; attempt++ {
		var resp *ChatResponse
		resp, err = r.Backend.Chat(ctx, req)
		if err == nil {
			return resp, nil
		}
		if !retryable(ctx, err) {
			return nil, err
		}
		if attempt >= retries {
			break
		}
		r.mu.Lock()
		r.retried++
		r.mu.Unlock()
		if serr := r.sleep(ctx, base<<attempt); serr != nil {
			return nil, errors.Join(err, serr)
		}
	}
	cool := r.Cooldown
	if cool <= 0 {
		cool = 30 * time.Second
	}
	r.mu.Lock()
	r.openUntil = r.now().Add(cool)
	r.tripped++
	r.mu.Unlock()
	return r.divert(ctx, req, fmt.Errorf("gateway: 后端 %s 重试 %d 次仍失败，熔断 %s: %w", r.Name(), retries, cool, err))
}

// divert 把请求交给备用后端；没有备用后端时返回原因。
func (r *Resilient) divert(ctx context.Context, req ChatRequest, why error) (*ChatResponse, error) {
	if r.Fallback == nil {
		return nil, why
	}
	r.mu.Lock()
	r.diverted++
	r.mu.Unlock()
	req.Model = "" // 用备用后端自己的模型名
	resp, err := r.Fallback.Chat(ctx, req)
	if err != nil {
		return nil, errors.Join(why, fmt.Errorf("备用后端 %s 也失败: %w", r.Fallback.Name(), err))
	}
	return resp, nil
}

// retryable：429、5xx、超时、连接错误重试；调用方自己取消或超时、4xx 和解析错误不重试。
func retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Status == 429 || he.Status >= 500
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
