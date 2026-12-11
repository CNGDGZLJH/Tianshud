package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitArgv(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"sleep 60", []string{"sleep", "60"}},
		{"sh -c 'sleep 40 & sleep 40 & wait'", []string{"sh", "-c", "sleep 40 & sleep 40 & wait"}},
		{`sh -c "echo hi"`, []string{"sh", "-c", "echo hi"}},
		{"  a   b  ", []string{"a", "b"}},
		{`a\ b c`, []string{"a b", "c"}},
		{`"a b" '' c`, []string{"a b", "", "c"}},
		{"false", []string{"false"}},
	}
	for _, c := range cases {
		got := splitArgv(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitArgv(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

// --sandbox 越界要在发请求之前就拒绝，别把非法级别递给守护进程。
func TestSpawnRejectsBadSandboxLevel(t *testing.T) {
	err := cmdSpawn([]string{"--cmd", "true", "--sandbox", "9"})
	if err == nil || !strings.Contains(err.Error(), "0..3") {
		t.Fatalf("--sandbox 9 期望被拒绝，得到 %v", err)
	}
}
