package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tianshu/internal/sched"
	"tianshu/internal/store"
)

// agents 端点依赖 root + cgroup（lifecycle.Spawn），在真机 itest 覆盖；
// 这里测 tasks 子集与鉴权中间件——纯用户态，CI 可跑。

func newTestServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sc := sched.New(sched.Resources{CPU: 2, Mem: 1e15}, nil)
	return NewServerWithDeps(nil, sc, st, nil)
}

func post(t *testing.T, s *Server, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{uid: 0}))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func get(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{uid: 0}))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestTasksRoundTrip(t *testing.T) {
	s := newTestServer(t)
	rec := post(t, s, "/v1/tasks", map[string]any{
		"id": "P", "role": "planner", "est": 1,
		"demand": map[string]any{"cpu": 1},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST code = %d body %s", rec.Code, rec.Body)
	}
	rec = post(t, s, "/v1/tasks", map[string]any{
		"id": "C", "role": "coder", "deps": []string{"P"}, "est": 2,
		"demand": map[string]any{"cpu": 1},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("dep task code = %d body %s", rec.Code, rec.Body)
	}
	// deps 缺失 → 409
	rec = post(t, s, "/v1/tasks", map[string]any{"id": "X", "deps": []string{"ghost"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("ghost dep code = %d, want 409", rec.Code)
	}
	// 服务端生成 id
	rec = post(t, s, "/v1/tasks", map[string]any{"role": "worker"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("auto-id code = %d", rec.Code)
	}
	var auto sched.Task
	_ = json.Unmarshal(rec.Body.Bytes(), &auto)
	if !strings.HasPrefix(auto.ID, "t-") {
		t.Fatalf("auto id = %q, want t-*", auto.ID)
	}
	// P 完成 → C 变 READY
	rec = post(t, s, "/v1/tasks/P/complete", map[string]any{"actual_s": 1.0})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete code = %d body %s", rec.Code, rec.Body)
	}
	rec = get(t, s, "/v1/tasks/C")
	var c sched.Task
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if c.State != sched.Ready {
		t.Fatalf("C state = %s, want READY", c.State)
	}
	// 404
	rec = get(t, s, "/v1/tasks/nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("404 code = %d", rec.Code)
	}
	// list
	rec = get(t, s, "/v1/tasks")
	var list []*sched.Task
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 3 {
		t.Fatalf("list len = %d, want 3", len(list))
	}
}

func TestAuthRejectsStranger(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest("GET", "/v1/tasks", nil)
	// 非 root 且 pid 不存在 → /proc 读不到 → 403
	req = req.WithContext(context.WithValue(req.Context(), peerKey{},
		peer{uid: 1000, pid: 999999}))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403 body=%s", rec.Code, rec.Body)
	}
	var eb Error
	if err := json.Unmarshal(rec.Body.Bytes(), &eb); err != nil || eb.Error == "" {
		t.Fatalf("错误体不合表 2.1：%s", rec.Body)
	}
}

func TestNotImplementedRoutes(t *testing.T) {
	// 第 1 周未实现的表 2.1 接口应返回 501（而非 404），证明路由已注册。
	s := newTestServer(t)
	rec := post(t, s, "/v1/bus/send", map[string]any{})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("bus/send code = %d, want 501 body=%s", rec.Code, rec.Body)
	}
}

func TestTaskProgramContract(t *testing.T) {
	s := newTestServer(t)
	dir := t.TempDir()
	rec := post(t, s, "/v1/tasks", map[string]any{"id": "swe", "role": "planner", "program": []string{"/bin/echo", "a b"}, "workdir": dir})
	if rec.Code != 201 {
		t.Fatal(rec.Body.String())
	}
	task, err := s.SC.Get("swe")
	if err != nil || len(task.Program) != 2 || task.Program[1] != "a b" || task.Workdir != dir {
		t.Fatalf("task=%+v err=%v", task, err)
	}
	for _, body := range []map[string]any{{"program": []string{}}, {"workdir": dir}, {"program": []string{"pwd"}, "workdir": "relative"}} {
		if rec := post(t, s, "/v1/tasks", body); rec.Code != 400 {
			t.Fatalf("%v: %d", body, rec.Code)
		}
	}
}
