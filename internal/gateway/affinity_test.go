package gateway

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// pmsg 拼一个请求：前三条是前缀（决定指纹），最后一条各不相同（假后端按它记顺序）。
func pmsg(prefix, last string) []Message {
	return []Message{
		{Role: "system", Content: prefix + "：系统提示"},
		{Role: "user", Content: prefix + "：仓库说明"},
		{Role: "user", Content: prefix + "：任务"},
		{Role: "user", Content: last},
	}
}

func TestFingerprint(t *testing.T) {
	a, b := Fingerprint(pmsg("A", "1")), Fingerprint(pmsg("A", "2"))
	if a == "" || a != b {
		t.Fatalf("前缀相同、后面不同，指纹应相同：%q %q", a, b)
	}
	if Fingerprint(pmsg("B", "1")) == a {
		t.Fatal("前缀不同，指纹应不同")
	}
	if Fingerprint(nil) != "" || len(Fingerprint(msg("x"))) != 16 {
		t.Fatal("空请求指纹为空，其余为 16 个十六进制字符")
	}
}

// affinityRun 在一个并发为 1 的后端上：先发一个前缀为 A 的请求占住后端，再按顺序排进 reqs，
// 全部放行后返回到达后端的顺序（第一个是占位请求）。
func affinityRun(t *testing.T, window int, reqs []struct {
	prefix, name string
	p            int
}) ([]string, *Gateway) {
	t.Helper()
	f := newFake(t, true)
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: f.backend("b"), MaxInflight: 1, AffinityWindow: window})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	call := func(prefix, name string, p int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Call(context.Background(), Request{Agent: name, Priority: p, Messages: pmsg(prefix, name)}); err != nil {
				t.Error(err)
			}
		}()
	}
	call("A", "占位", 0)
	waitFor(t, "占位请求进到后端", func() bool { return f.cur.Load() == 1 })
	for i, r := range reqs {
		call(r.prefix, r.name, r.p)
		waitFor(t, "请求进队", func() bool { return g.Queued("b") == i+1 })
	}
	for range len(reqs) + 1 {
		f.gate <- struct{}{}
	}
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...), g
}

type areq = struct {
	prefix, name string
	p            int
}

func TestAffinitySamePriority(t *testing.T) {
	reqs := []areq{{"B", "b1", 5}, {"A", "a1", 5}, {"B", "b2", 5}, {"A", "a2", 5}}
	// 关闭亲和：严格先来先发
	if got, _ := affinityRun(t, 0, reqs); fmt.Sprint(got) != fmt.Sprint([]string{"占位", "b1", "a1", "b2", "a2"}) {
		t.Fatalf("关闭亲和时顺序 %v", got)
	}
	// 打开亲和：刚服务过 A，A 前缀的先发；之后 B 最近，B 的接着发
	got, g := affinityRun(t, 1, reqs)
	if fmt.Sprint(got) != fmt.Sprint([]string{"占位", "a1", "a2", "b1", "b2"}) {
		t.Fatalf("打开亲和时顺序 %v", got)
	}
	st := g.Stats()["b"]
	if st.Dispatched != 5 || st.Jumped != 2 || st.Warm != 3 {
		t.Fatalf("统计 %+v，应为放行 5、插队 2（a1、a2）、热 3（a1、a2、b2）", st)
	}
}

func TestAffinityRespectsPriorityWindow(t *testing.T) {
	// b1 优先级比 a1 高 1：窗口为 1 时不能越过它，窗口为 2 时可以
	reqs := []areq{{"B", "b1", 6}, {"A", "a1", 5}}
	if got, _ := affinityRun(t, 1, reqs); fmt.Sprint(got) != fmt.Sprint([]string{"占位", "b1", "a1"}) {
		t.Fatalf("窗口 1 时顺序 %v", got)
	}
	if got, _ := affinityRun(t, 2, reqs); fmt.Sprint(got) != fmt.Sprint([]string{"占位", "a1", "b1"}) {
		t.Fatalf("窗口 2 时顺序 %v", got)
	}
}

func TestAffinityNoStarvation(t *testing.T) {
	// 队头 b1 后面排着 6 个 A 前缀的请求：它最多被越过 maxAffinitySkips 次
	reqs := []areq{{"B", "b1", 5}}
	for i := range 6 {
		reqs = append(reqs, areq{"A", fmt.Sprintf("a%d", i), 5})
	}
	got, _ := affinityRun(t, 1, reqs)
	pos := -1
	for i, n := range got {
		if n == "b1" {
			pos = i
		}
	}
	if pos != 1+maxAffinitySkips {
		t.Fatalf("b1 在第 %d 个发出（顺序 %v），应在被越过 %d 次后发出", pos, got, maxAffinitySkips)
	}
}

func TestKVLimit(t *testing.T) {
	k := KVLimit{Capacity: 1000}
	if !k.Admit("v", 500, 400) || k.Admit("v", 500, 401) {
		t.Fatal("默认上限是容量的 90%")
	}
	if (KVLimit{Capacity: 1000, Ratio: 0.5}).Admit("v", 0, 501) {
		t.Fatal("Ratio 应生效")
	}
	// 在网关里：容量 100，第一个请求预估 60 在推理，第二个预估 40 放不下（>90），要等第一个结束
	f := newFake(t, true)
	g, err := NewWithLanes("v", 0, nil, LaneConfig{Backend: f.backend("v"), KV: KVLimit{Capacity: 100}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, est := range []int64{60, 40} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Call(context.Background(), Request{Agent: "a", Messages: msg("x"), EstTokens: est}); err != nil {
				t.Error(err)
			}
		}()
		if est == 60 {
			waitFor(t, "第一个请求进到后端", func() bool { return f.cur.Load() == 1 })
		}
	}
	waitFor(t, "第二个请求因 KV 准入排队", func() bool { return g.Queued("v") == 1 })
	if f.cur.Load() != 1 {
		t.Fatal("KV 不够时不应放行第二个请求")
	}
	f.gate <- struct{}{}
	waitFor(t, "第一个结束后第二个放行", func() bool { return g.Queued("v") == 0 && f.cur.Load() == 1 })
	f.gate <- struct{}{}
	wg.Wait()
}

func TestRouteByFingerprint(t *testing.T) {
	f := newFake(t, false)
	g, err := NewWithLanes("v1", 0, nil,
		LaneConfig{Backend: f.backend("v1"), Group: "qwen", AffinityWindow: 1},
		LaneConfig{Backend: f.backend("v2"), Group: "qwen", AffinityWindow: 1})
	if err != nil {
		t.Fatal(err)
	}
	call := func(backend, prefix string) *Result {
		t.Helper()
		r, err := g.Call(context.Background(), Request{Agent: "a", Backend: backend, Messages: pmsg(prefix, "x")})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := call("v2", "A"); r.Backend != "v2" || r.Warm {
		t.Fatalf("第一次 A 发到 v2，冷：%+v", r)
	}
	// 之后不指定实例（默认 v1）的 A 请求应跟到 v2，而且是热的
	if r := call("", "A"); r.Backend != "v2" || !r.Warm || r.Prefix == "" {
		t.Fatalf("A 应发到服务过它的 v2：%+v", r)
	}
	// 新前缀 B：两个实例都闲，留在默认的 v1
	if r := call("", "B"); r.Backend != "v1" || r.Warm {
		t.Fatalf("B 应留在 v1：%+v", r)
	}
	if r := call("v2", "B"); r.Backend != "v1" {
		t.Fatalf("B 已在 v1 上热，指定 v2 也跟到 v1：%+v", r)
	}
}
