package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestGuestSnapshotIsolation(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	cp := &GuestSnapshots{}
	r := GuestReadFileRunner{
		Sockets: map[string]string{"a": first, "b": second}, Snapshots: map[string]*GuestSnapshots{first: cp},
	}
	s := Spec{Agent: "a", Policy: "reader", Level: L3, Cmd: []string{"read_file", "f"}}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	for _, run := range []func(context.Context, Spec) (Result, error){r.Run, r.RunWithSnapshot} {
		var dialErr *net.OpError
		if _, err := run(context.Background(), s); err == nil || errors.As(err, &dialErr) {
			t.Fatalf("同一 VM 正忙时不得发送请求: %v", err)
		}
	}
	s.Agent = "b"
	var dialErr *net.OpError
	if _, err := r.RunWithSnapshot(context.Background(), s); err == nil || errors.As(err, &dialErr) {
		t.Fatalf("不能借用其他 VM 的快照配置: %v", err)
	}
	if _, err := r.Run(context.Background(), s); !errors.As(err, &dialErr) {
		t.Fatalf("其他 VM 的普通请求应继续尝试连接: %v", err)
	}
	data, err := json.Marshal(Result{SnapshotDir: root})
	if err != nil || bytes.Contains(data, []byte(root)) {
		t.Fatalf("宿主快照路径不能出现在 JSON 结果中：%s, %v", data, err)
	}
}

func TestGuestSnapshotFailure(t *testing.T) {
	for _, fail := range []string{"Paused", "save", "Resumed", "cancelPaused", "cancelSave"} {
		t.Run(fail, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			socket := filepath.Join(t.TempDir(), "api")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var calls []string
			server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				step := "save"
				if r.URL.Path == "/vm" {
					var body struct{ State string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					step = body.State
				}
				mu.Lock()
				calls = append(calls, step)
				mu.Unlock()
				if (step == "Paused" && fail == "cancelPaused") || (step == "save" && fail == "cancelSave") {
					cancel()
				}
				if step == fail {
					http.Error(w, "mock failure", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})}
			go func() {
				if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
					t.Errorf("测试服务: %v", err)
				}
			}()
			t.Cleanup(func() { _ = server.Close() })
			guest := filepath.Join(t.TempDir(), "guest")
			parent := t.TempDir()
			cp := &GuestSnapshots{API: FirecrackerAPI{Socket: socket}, Directory: parent}
			r := GuestReadFileRunner{Sockets: map[string]string{"a": guest}, Snapshots: map[string]*GuestSnapshots{guest: cp}}
			s := Spec{Agent: "a", Policy: "reader", Level: L3, Cmd: []string{"read_file", "f"}}
			invalid := s
			invalid.Cmd = []string{"read_file", strings.Repeat("x", 4097)}
			if _, err := r.RunWithSnapshot(ctx, invalid); err == nil {
				t.Fatal("超出协议长度的路径应在暂停前被拒绝")
			}
			res, err := r.RunWithSnapshot(ctx, s)
			var dialErr *net.OpError
			if err == nil || errors.As(err, &dialErr) || len(res.Stdout) != 0 {
				t.Fatalf("失败后不得拨号到 guest：%+v, %v", res, err)
			}
			if (fail == "cancelPaused" || fail == "cancelSave") && !errors.Is(err, context.Canceled) {
				t.Fatalf("取消原因丢失: %v", err)
			}
			want := []string{"Paused", "save", "Resumed"}
			if fail == "Paused" || fail == "cancelPaused" {
				want = []string{"Paused", "Resumed"}
			}
			mu.Lock()
			got := append([]string(nil), calls...)
			mu.Unlock()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("调用顺序 %v，期望 %v", got, want)
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if fail == "Resumed" || fail == "cancelSave" {
				if len(entries) != 1 || filepath.Join(parent, entries[0].Name()) != res.SnapshotDir {
					t.Fatalf("应保留已完成快照：%+v", res)
				}
			} else if res.SnapshotDir != "" || len(entries) != 0 {
				t.Fatalf("返回了未完成的快照：%+v", res)
			}
			_, err = r.Run(context.Background(), s)
			if err == nil || errors.As(err, &dialErr) != (fail != "Resumed") {
				t.Fatalf("后续读取只能在确认恢复运行后尝试连接：%v", err)
			}
		})
	}
}
