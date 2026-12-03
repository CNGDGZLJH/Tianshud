package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/obs"
)

func TestEventSubscription(t *testing.T) {
	s := newTestServer(t)
	s.Events = obs.NewHub()
	a := &acb.ACB{ID: "a-1", State: acb.Ready, CgroupPath: "/sys/fs/cgroup/tianshu/a-1"}
	if err := s.ST.PutACB(a); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ group, header string }{
		{"", "a-1"}, {a.CgroupPath, ""}, {a.CgroupPath + "0", "a-1"}, {a.CgroupPath, "a-2"},
	} {
		r := httptest.NewRequest("GET", "/v1/events", nil)
		r.Header.Set("X-Agent-Id", tc.header)
		if tc.group != "" {
			r = r.WithContext(context.WithValue(r.Context(), peerKey{}, peer{pid: 1, group: tc.group}))
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("组 %q 申请订阅 %q 得到 HTTP %d", tc.group, tc.header, w.Code)
		}
	}

	done := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerKey{}, peer{pid: 1, group: a.CgroupPath})))
	}))
	defer host.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", host.URL+"/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-Agent-Id", a.ID)
	resp, err := host.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("订阅响应 %s，头部 %v", resp.Status, resp.Header)
	}
	s.Events.Publish(obs.Event{Kind: "policy.deny", Agent: "a-2"})
	s.Events.Publish(obs.Event{Kind: "tool.call", Agent: a.ID})
	scan := bufio.NewScanner(resp.Body)
	if !scan.Scan() || scan.Text() != "id: 2" || !scan.Scan() || !strings.Contains(scan.Text(), `"agent":"a-1"`) ||
		!scan.Scan() || scan.Text() != "" {
		t.Fatalf("收到意外 SSE 帧: %q (%v)", scan.Text(), scan.Err())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("断开客户端后订阅未结束")
	}
}

// 观测面板以运维身份（root）订阅：收到所有 Agent 的事件；非 root、Agent 的 cgroup 里的进程都不行。
func TestOperatorEventStream(t *testing.T) {
	s := newTestServer(t)
	s.Events = obs.NewHub()
	for _, p := range []peer{
		{uid: 4242424, pid: 1, group: "/user.slice/x"},
		{uid: 0, pid: 1, group: "/sys/fs/cgroup/tianshu/a-1"},
		{uid: 0, pid: 0, group: "/user.slice/x"},
	} {
		r := httptest.NewRequest("GET", "/v1/events", nil)
		r = r.WithContext(context.WithValue(r.Context(), peerKey{}, p))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("对端 %+v 订阅全部事件得到 HTTP %d", p, w.Code)
		}
	}

	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerKey{}, peer{uid: 0, pid: 1, group: "/user.slice/x"})))
	}))
	defer host.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", host.URL+"/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := host.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("运维订阅得到 %s", resp.Status)
	}
	s.Events.Publish(obs.Event{Kind: "policy.deny", Agent: "a-2"})
	s.Events.Publish(obs.Event{Kind: "llm.call", Agent: "a-1"})
	scan := bufio.NewScanner(resp.Body)
	var got []string
	for len(got) < 2 && scan.Scan() {
		if line := scan.Text(); strings.HasPrefix(line, "data: ") {
			got = append(got, line)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], `"agent":"a-2"`) || !strings.Contains(got[1], `"agent":"a-1"`) {
		t.Fatalf("运维收到 %q", got)
	}
}
