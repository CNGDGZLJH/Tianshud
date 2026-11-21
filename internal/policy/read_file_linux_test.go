package policy

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"tianshu/internal/sandbox"
)

func TestReadFileL1(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BWRAP") != "1" {
		t.Skip("设置 TIANSHU_TEST_BWRAP=1 以实际运行 bubblewrap")
	}
	p, err := LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	input := func(data string) *os.File {
		t.Helper()
		name := filepath.Join(t.TempDir(), "input")
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		if _, err := f.Seek(0, io.SeekEnd); err != nil {
			t.Fatal(err)
		}
		// 分配后替换同名文件，执行器仍应独立地从原句柄开头读取。
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("替换后的文件"), 0600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	first, second := input("第一份\n"), input("第二份\n")
	r := sandbox.ReadFileRunner{Inputs: map[string]map[string]*os.File{
		"a": {"src/demo": first, ".env": first}, "b": {"src/demo": second},
	}}
	e := Executor{Policies: p, Tools: map[string]ToolBuilder{"read_file": BuildReadFile}, Runners: []sandbox.Runner{r}}
	read := func(agent, name string) (sandbox.Result, error) {
		return e.RunTool(context.Background(), agent, "coder", "read_file", map[string]any{"path": name})
	}
	for _, tc := range []struct{ agent, want string }{{"a", "第一份\n"}, {"b", "第二份\n"}, {"a", "第一份\n"}} {
		res, err := read(tc.agent, "src/demo")
		if err != nil || res.ExitCode != 0 || string(res.Stdout) != tc.want {
			t.Fatalf("Agent %s：结果 %+v，错误 %v", tc.agent, res, err)
		}
	}
	if off, err := first.Seek(0, io.SeekCurrent); err != nil || off != int64(len("第一份\n")) {
		t.Fatalf("读取改变了分配方的文件位置：%d, %v", off, err)
	}
	if res, err := read("a", ".env"); !errors.Is(err, ErrToolDenied) || len(res.Stdout) != 0 {
		t.Fatalf("即使已分配也不能读取禁止文件：%+v, %v", res, err)
	}
	for _, tc := range []struct{ agent, name string }{{"c", "src/demo"}, {"a", "src/unknown"}} {
		if res, err := read(tc.agent, tc.name); err == nil || len(res.Stdout) != 0 {
			t.Fatalf("不应返回未分配的文件：%+v, %v", res, err)
		}
	}
}
