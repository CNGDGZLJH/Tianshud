package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

var _ Runner = LocalRunner{}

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
