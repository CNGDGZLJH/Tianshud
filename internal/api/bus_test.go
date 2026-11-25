package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tianshu/internal/bus"
	"tianshu/internal/sched"
	"tianshu/internal/store"
)

func newBusServer(t *testing.T) (*Server, *bus.MemBus) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mb, err := bus.NewMemBus(bus.WithLog(bus.NewStoreLog(st)))
	if err != nil {
		t.Fatal(err)
	}
	sc := sched.New(sched.Resources{CPU: 2, Mem: 1e15}, nil)
	return NewServerWithDeps(nil, sc, st, mb), mb
}

// putJSON 发一个带 root 凭据的 PUT 请求（黑板写用）。
func putJSON(t *testing.T, s *Server, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("PUT", path, bytes.NewReader(b))
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{uid: 0}))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestBusSendRecvHTTP(t *testing.T) {
	s, _ := newBusServer(t)
	rec := post(t, s, "/v1/bus/send", map[string]any{
		"from": "a-1", "to": "a-2", "kind": "request", "text": "补丁已写好",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("send code = %d body %s", rec.Code, rec.Body)
	}
	rec = get(t, s, "/v1/bus/recv?agent=a-2&timeout_s=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("recv code = %d body %s", rec.Code, rec.Body)
	}
	var m bus.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Text != "补丁已写好" || m.From != "a-1" {
		t.Fatalf("消息不对：%+v", m)
	}
}

func TestBusBackpressureHTTP(t *testing.T) {
	s, mb := newBusServer(t)
	ctx := context.WithValue(context.Background(), peerKey{}, peer{uid: 0})
	for i := 0; i < bus.MailboxCap; i++ {
		if err := mb.Send(ctx, bus.Message{To: "a-2", Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	rec := post(t, s, "/v1/bus/send", map[string]any{"to": "a-2", "text": "overflow"})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("信箱满应 429，实际 %d body %s", rec.Code, rec.Body)
	}
}

func TestBusRecvTimeoutHTTP(t *testing.T) {
	s, _ := newBusServer(t)
	rec := get(t, s, "/v1/bus/recv?agent=nobody&timeout_s=0.1")
	if rec.Code != http.StatusRequestTimeout {
		t.Fatalf("无消息超时应 408，实际 %d", rec.Code)
	}
}

func TestBoardCASHTTP(t *testing.T) {
	s, _ := newBusServer(t)
	rec := putJSON(t, s, "/v1/board/k", map[string]any{"version": 0, "value": map[string]any{"n": 1}})
	if rec.Code != http.StatusOK {
		t.Fatalf("首次 CAS 应 200，实际 %d body %s", rec.Code, rec.Body)
	}
	rec = putJSON(t, s, "/v1/board/k", map[string]any{"version": 0, "value": map[string]any{"n": 2}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("版本不匹配应 409，实际 %d", rec.Code)
	}
	rec = get(t, s, "/v1/board/k")
	if rec.Code != http.StatusOK {
		t.Fatalf("board get 应 200，实际 %d", rec.Code)
	}
	var e bus.Entry
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Version != 1 {
		t.Fatalf("版本应为 1，实际 %d", e.Version)
	}
	rec = get(t, s, "/v1/board/missing")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("缺失键应 404，实际 %d", rec.Code)
	}
}

func TestBusNilDeps501(t *testing.T) {
	s := NewServer()
	rec := post(t, s, "/v1/bus/send", map[string]any{"to": "a-1"})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("nil bus 应 501，实际 %d", rec.Code)
	}
}
