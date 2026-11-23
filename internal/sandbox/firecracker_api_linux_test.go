package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirecrackerSnapshotFailure(t *testing.T) {
	parent := t.TempDir()
	socket := filepath.Join(t.TempDir(), "api.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"snapshot_path"`
		}
		if r.Method != http.MethodPut || r.URL.Path != "/snapshot/create" || json.NewDecoder(r.Body).Decode(&req) != nil ||
			filepath.Dir(filepath.Dir(req.Path)) != parent {
			t.Error("创建快照请求格式有误")
			http.Error(w, "bad request", 400)
			return
		}
		if err := os.WriteFile(req.Path, []byte("partial"), 0600); err != nil {
			t.Error(err)
		}
		http.Error(w, "snapshot failed", 400)
	})}
	go func() {
		if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("测试服务: %v", err)
		}
	}()
	t.Cleanup(func() { _ = server.Close() })
	api := FirecrackerAPI{Socket: socket}
	path, err := api.SavePaused(context.Background(), parent)
	if path != "" || err == nil || !strings.Contains(err.Error(), "snapshot failed") {
		t.Fatalf("创建失败：%q, %v", path, err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("存在不完整快照：%v, %v", entries, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := api.Restore(ctx, parent); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消原因丢失：%v", err)
	}
}
