package sandbox

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

var _ Runner = LocalRunner{}

func TestLocalRunnerRejectsNonL0(t *testing.T) {
	for _, level := range []Level{L1, L2, L3, -1, 4} {
		spec := Spec{Level: level, Cmd: []string{os.Args[0], "-test.run=^$"}}
		res, err := (LocalRunner{}).Run(context.Background(), spec)
		if err == nil || len(res.Stdout) != 0 {
			t.Errorf("L%d 不应启动测试子进程：%+v, %v", level, res, err)
		}
	}
}

func TestLocalRunner(t *testing.T) {
	r := LocalRunner{}
	ctx := context.Background()

	res, err := r.Run(ctx, Spec{Cmd: []string{"sh", "-c", "echo hi; exit 3"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || strings.TrimSpace(string(res.Stdout)) != "hi" {
		t.Fatalf("结果不对：%+v", res)
	}

	res, err = r.Run(ctx, Spec{Cmd: []string{"sleep", "5"}, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("应当超时：%+v", res)
	}

	if _, err := r.Run(ctx, Spec{Cmd: []string{"/不存在的命令"}}); err == nil {
		t.Fatal("命令不存在时应当返回错误")
	}
}
