package protocol

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestHello(t *testing.T) {
	var b bytes.Buffer
	if err := WriteHello(&b, "v0.1-5-gabcd"); err != nil {
		t.Fatal(err)
	}
	got, err := ReadHello(bufio.NewReader(&b))
	if err != nil || got != "v0.1-5-gabcd" {
		t.Fatalf("版本 %q，错误 %v", got, err)
	}
	for _, line := range []string{"", "TSAGENT/2 dev\n", "TSAGENT/1 \n", "TSAGENT/1 dev", "TSAGENT/1 a b\n", "TSAGENT/1 x\x1b\n", "TSAGENT/1 " + strings.Repeat("x", 129) + "\n"} {
		if _, err := ReadHello(bufio.NewReader(strings.NewReader(line))); err == nil {
			t.Errorf("应拒绝不合法的问候帧 %q", line)
		}
	}
	if err := WriteHello(&b, "bad\nversion"); err == nil || b.Len() != 0 {
		t.Fatal("非法版本不能写出")
	}
}
