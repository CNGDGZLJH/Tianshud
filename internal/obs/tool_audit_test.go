package obs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestToolAudit(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe(2)
	defer cancel()
	var buf bytes.Buffer
	a := NewToolAudit(&buf, h)
	for _, outcome := range []string{"ok", "denied"} {
		if err := a.Record("a-1", "coder", "read_file", outcome, ""); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || len(ch) != 2 {
		t.Fatalf("审计行数 %d，事件数 %d", len(lines), len(ch))
	}
	for i, kind := range []string{"tool.call", "policy.deny"} {
		var e Event
		if err := json.Unmarshal([]byte(lines[i]), &e); err != nil {
			t.Fatal(err)
		}
		live := <-ch
		if e.Kind != kind || e.Agent != "a-1" || e.Data["role"] != "coder" || e.Data["tool"] != "read_file" ||
			live.Kind != kind || !live.Time.Equal(e.Time) || live.Seq != uint64(i+1) || e.Seq != live.Seq {
			t.Fatalf("审计记录 %+v，事件 %+v", e, live)
		}
	}
	r, w := io.Pipe()
	_ = r.Close()
	defer func() { _ = w.Close() }()
	if err := NewToolAudit(w, h).Record("a-1", "coder", "read_file", "ok", ""); !errors.Is(err, io.ErrClosedPipe) || len(ch) != 0 {
		t.Fatalf("审计写失败后得到 %v，事件数 %d", err, len(ch))
	}
}
