package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 上一个 tianshud 留下的同名空目录不能让这次调用悄悄脱离受管 cgroup（12.16 补审）。
func TestMkCallCgroupReplacesStaleEmptyDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tool-1")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mkCallCgroup(p); err != nil {
		t.Fatalf("同名空目录应删掉重建：%v", err)
	}
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		t.Fatalf("重建后目录应存在：%v", err)
	}
	// 删不掉（这里用非空目录模拟“还有进程”）时要报错，不能当成功
	if err := os.WriteFile(filepath.Join(p, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mkCallCgroup(p); err == nil {
		t.Fatal("删不掉的同名目录应报错")
	}
}

func TestSweepCallCgroupsRemovesOnlyEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"tool-1", "tool-2"} {
		if err := os.Mkdir(filepath.Join(dir, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "tool-2", "busy"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sweepCallCgroups(dir)
	if _, err := os.Stat(filepath.Join(dir, "tool-1")); !os.IsNotExist(err) {
		t.Fatal("空的旧目录应被清掉")
	}
	if _, err := os.Stat(filepath.Join(dir, "tool-2")); err != nil {
		t.Fatal("非空的应留着")
	}
}
