package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealth(t *testing.T) {
	rec := httptest.NewRecorder()
	NewServer().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("health: %d %s", rec.Code, rec.Body)
	}
}

// 表 2.1 的每个接口都已注册；还没实现的返回 501。
func TestRoutesRegistered(t *testing.T) {
	s := NewServer()
	r := strings.NewReplacer("{id}", "a-1", "{key}", "k")
	for _, rt := range Routes {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(rt.Method, r.Replace(rt.Path), nil))
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			t.Errorf("%s %s 没有注册：%d", rt.Method, rt.Path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/agents/1", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("GET /v1/agents/1 应当返回 501，实际 %d", rec.Code)
	}
}
