package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tianshu/internal/obs"
)

func TestAuditVerify(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool-audit.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	a, err := obs.OpenToolAudit(f, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"ok", "denied"} {
		if err := a.Record("a-1", "coder", "git_push", o, ""); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()

	// 按配置文件找 data_dir 下的日志
	cfg := filepath.Join(dir, "tianshud.yaml")
	if err := os.WriteFile(cfg, []byte("data_dir: "+dir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdAudit([]string{"verify", "--config", cfg, "--head", a.Head()}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 条记录，哈希链完整") || !strings.Contains(out.String(), a.Head()) {
		t.Fatalf("输出：%s", out.String())
	}

	// 末端对不上：最后一行被改
	err = cmdAudit([]string{"verify", "--head", strings.Repeat("a", 64), path}, &out)
	if !errors.Is(err, obs.ErrAuditChain) {
		t.Fatalf("末端不符应报断链，得到 %v", err)
	}

	// 改中间一行
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.Replace(raw, []byte(`"outcome":"ok"`), []byte(`"outcome":"denied"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdAudit([]string{"verify", path}, &out); !errors.Is(err, obs.ErrAuditChain) || !strings.Contains(err.Error(), "第 2 行") {
		t.Fatalf("应报第 2 行断链，得到 %v", err)
	}
	if err := cmdAudit([]string{"check"}, &out); err == nil {
		t.Fatal("未知子命令应报错")
	}
}

func TestPolicyCheck(t *testing.T) {
	var out bytes.Buffer
	if err := cmdPolicy([]string{"check", "../../policies"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "全部校验通过") || !strings.Contains(out.String(), "coder") {
		t.Fatalf("输出：%s", out.String())
	}
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "coder.yaml"), []byte("role: coder\nsandbox: {default: 1}\ntools: {alow: [bash]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdPolicy([]string{"check", bad}, &out); err == nil || !strings.Contains(err.Error(), "alow") {
		t.Fatalf("拼错的字段应报出来，得到 %v", err)
	}
}
