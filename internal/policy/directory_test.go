package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("coder.yaml", "role: coder\ntools: {allow: [read_file]}")
	write("tester.yaml", "role: tester\ntools: {allow: [run_tests]}")
	checker, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, tool string
		allow      bool
	}{
		{"coder", "read_file", true},
		{"tester", "run_tests", true},
		{"tester", "read_file", false},
		{"unknown", "run_tests", false},
	} {
		if d := checker.CheckTool("a-1", tc.role, tc.tool, nil); d.Allow != tc.allow {
			t.Errorf("%s/%s: %+v", tc.role, tc.tool, d)
		}
	}
	for _, invalid := range []string{"role: coder", "[", "tools: {}"} {
		write("extra.yaml", invalid)
		if checker, err := LoadDir(dir); err == nil || checker != nil {
			t.Errorf("应拒绝整批加载：%q", invalid)
		}
	}
}
