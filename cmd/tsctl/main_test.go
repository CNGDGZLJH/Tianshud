package main

import (
	"reflect"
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
