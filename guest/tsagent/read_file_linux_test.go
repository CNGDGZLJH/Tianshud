package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"tianshu/guest/protocol"
)

func TestServeReadFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte{0, 1, 255}
	if err := os.WriteFile(filepath.Join(root, "src", "input"), data, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src/input", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large"), make([]byte, protocol.MaxFileBytes+1), 0400); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"src/input", "missing", "alias/input", "link", "pipe", "src", "large"} {
		var req, reply bytes.Buffer
		if err := protocol.WriteReadFile(&req, name); err != nil {
			t.Fatal(err)
		}
		if err := serveReadFile(&req, &reply, root); err != nil {
			t.Fatal(err)
		}
		got, err := protocol.ReadFileReply(&reply)
		if name == "src/input" {
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("读取普通文件：%x, %v", got, err)
			}
		} else if err == nil || len(got) != 0 {
			t.Errorf("应拒绝读取 %s", name)
		}
	}
	var empty bytes.Buffer
	if err := serveReadFile(&empty, &empty, root); err != nil || empty.Len() != 0 {
		t.Fatalf("仅探测版本的旧宿主关闭了连接：%v", err)
	}
}
