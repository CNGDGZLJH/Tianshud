package sched

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCgroupEnforcerWritesWeight(t *testing.T) {
	e := NewCgroupEnforcer()
	dir := t.TempDir()
	cases := []struct {
		c    Class
		want string
	}{
		{Critical, "800"},
		{Normal, "100"},
		{Background, "10"},
	}
	for _, tc := range cases {
		if err := e.SetClass(dir, tc.c); err != nil {
			t.Fatalf("SetClass(%d): %v", tc.c, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "cpu.weight"))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tc.want {
			t.Fatalf("class %d cpu.weight = %q, want %q", tc.c, b, tc.want)
		}
	}
	if err := e.Forget(dir); err != nil {
		t.Fatal(err)
	}
	if e.Name() != "cgroup" {
		t.Fatalf("Name = %q", e.Name())
	}
}

func TestCgroupEnforcerRejectsBadInput(t *testing.T) {
	e := NewCgroupEnforcer()
	dir := t.TempDir()
	if err := e.SetClass(dir, Class(3)); err == nil {
		t.Fatal("未知类别应报错")
	}
	bad := CgroupEnforcer{Weights: [3]int{0, 100, 10}}
	if err := bad.SetClass(dir, Critical); err == nil {
		t.Fatal("权重 0 应报错")
	}
}
