package obs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openAudit(t *testing.T, path string) (*ToolAudit, *os.File) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	a, err := OpenToolAudit(f, NewHub())
	if err != nil {
		t.Fatal(err)
	}
	return a, f
}

func verifyFile(t *testing.T, path string) (ChainReport, error) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return VerifyAuditLog(bytes.NewReader(b))
}

// 重启后续链：两次进程写的记录连成一条链，Head 与校验结果一致。
func TestAuditChainAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool-audit.jsonl")
	a, f := openAudit(t, path)
	if a.Head() != ZeroHash {
		t.Fatalf("空日志的末端应是 ZeroHash，得到 %s", a.Head())
	}
	for _, o := range []string{"ok", "denied", "unavailable"} {
		if err := a.Record("a-1", "coder", "bash", o, ""); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()
	b, _ := openAudit(t, path)
	if b.Head() != a.Head() {
		t.Fatalf("重新打开后末端 %s，原来 %s", b.Head(), a.Head())
	}
	if err := b.Record("a-2", "tester", "read_file", "ok", ""); err != nil {
		t.Fatal(err)
	}
	rep, err := verifyFile(t, path)
	if err != nil || rep.Records != 4 || rep.Legacy != 0 || rep.Head != b.Head() {
		t.Fatalf("校验 %+v，%v；末端应为 %s", rep, err, b.Head())
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(strings.SplitN(string(raw), "\n", 2)[0], `"prev":"`+ZeroHash+`"`) {
		t.Fatalf("第一行的 prev 应为 ZeroHash：%s", raw)
	}
}

// 改、删、插任一行，校验都指出断在哪一行。
func TestAuditChainDetectsTampering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool-audit.jsonl")
	a, _ := openAudit(t, path)
	for _, o := range []string{"ok", "denied", "ok", "denied"} {
		if err := a.Record("a-1", "coder", "git_push", o, "能力表明确禁止此工具"); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.ReadFile(path)
	lines := strings.SplitAfter(strings.TrimSuffix(string(orig), "\n"), "\n")
	for _, tc := range []struct {
		name  string
		edit  func([]string) []string
		where string
	}{
		{"把拒绝改成放行", func(l []string) []string {
			l[1] = strings.Replace(l[1], `"outcome":"denied"`, `"outcome":"ok"`, 1)
			return l
		}, "第 3 行"},
		{"删掉一行", func(l []string) []string { return append(l[:1:1], l[2:]...) }, "第 2 行"},
		{"插入一行", func(l []string) []string {
			return append([]string{l[0], l[0]}, l[1:]...)
		}, "第 2 行"},
		{"加链后插入旧格式记录", func(l []string) []string {
			return append([]string{l[0], `{"seq":9,"kind":"tool.call"}` + "\n"}, l[1:]...)
		}, "第 2 行"},
		{"截断成半行", func(l []string) []string {
			l[2] = l[2][:10] + "\n"
			return l
		}, "第 3 行"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edited := tc.edit(append([]string(nil), lines...))
			_, err := VerifyAuditLog(strings.NewReader(strings.Join(edited, "")))
			if !errors.Is(err, ErrAuditChain) || !strings.Contains(err.Error(), tc.where) {
				t.Fatalf("应报 %s 断链，得到 %v", tc.where, err)
			}
		})
	}
	// 改最后一行链上看不出来，只能和服务日志里留的末端对照
	edited := append([]string(nil), lines...)
	edited[3] = strings.Replace(edited[3], `"outcome":"denied"`, `"outcome":"ok"`, 1)
	rep, err := VerifyAuditLog(strings.NewReader(strings.Join(edited, "")))
	if err != nil || rep.Head == a.Head() {
		t.Fatalf("改最后一行后链仍完整，但末端必须和留底的不同：%+v %v", rep, err)
	}
}

// 加链以前的旧日志：旧记录算作开头的一段，后面的新记录从它们接上。
func TestAuditChainLegacyPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool-audit.jsonl")
	legacy := `{"seq":1,"time":"2026-11-29T00:00:00Z","kind":"tool.call","agent":"a-1"}` + "\n" +
		`{"seq":2,"time":"2026-11-29T00:00:01Z","kind":"policy.deny","agent":"a-1"}` + "\n"
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := openAudit(t, path)
	if err := a.Record("a-1", "coder", "read_file", "ok", ""); err != nil {
		t.Fatal(err)
	}
	rep, err := verifyFile(t, path)
	if err != nil || rep.Records != 3 || rep.Legacy != 2 || rep.Head != a.Head() {
		t.Fatalf("校验 %+v，%v", rep, err)
	}
}

// 上次写到一半退出：续写前补换行，新记录不粘在残行上；校验指出残行。
func TestAuditChainPartialLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool-audit.jsonl")
	a, f := openAudit(t, path)
	if err := a.Record("a-1", "coder", "read_file", "ok", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(`{"seq":2,"ki`)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	b, _ := openAudit(t, path)
	if err := b.Record("a-1", "coder", "read_file", "ok", ""); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if n := strings.Count(string(raw), "\n"); n != 3 {
		t.Fatalf("应有 3 行（含残行），得到 %d：%s", n, raw)
	}
	if _, err := verifyFile(t, path); !errors.Is(err, ErrAuditChain) || !strings.Contains(err.Error(), "第 2 行") {
		t.Fatalf("应指出第 2 行是残行，得到 %v", err)
	}
}
