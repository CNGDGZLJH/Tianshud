package protocol

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestExecRoundTrip(t *testing.T) {
	var b bytes.Buffer
	req := ExecRequest{Cmd: []string{"python3", "-c", "print(1)"}, Stdin: []byte{0, 0xff}, TimeoutMS: 1000}
	if err := WriteCall(&b, OpExec, req); err != nil {
		t.Fatal(err)
	}
	op, data, err := ReadCall(&b)
	if err != nil || op != OpExec || !bytes.Contains(data, []byte(`"python3"`)) {
		t.Fatalf("ReadCall: %d %s %v", op, data, err)
	}
	var reply bytes.Buffer
	if err := WriteResult(&reply, ExecResult{Exit: 3, Stdout: []byte("hi\n"), MS: 5}); err != nil {
		t.Fatal(err)
	}
	var got ExecResult
	if err := ReadResult(&reply, &got); err != nil || got.Exit != 3 || string(got.Stdout) != "hi\n" {
		t.Fatalf("ReadResult: %+v %v", got, err)
	}
}

func TestGuestErrorAndReadFileCompat(t *testing.T) {
	var b bytes.Buffer
	if err := WriteError(&b, strings.Repeat("x", 10000)); err != nil {
		t.Fatal(err)
	}
	var ge *GuestError
	if err := ReadResult(&b, nil); !errors.As(err, &ge) || len(ge.Msg) != maxErrorBytes {
		t.Fatalf("应当是截断的 GuestError：%v", err)
	}
	// 旧的 read_file 请求经 ReadCall 也能认出来
	b.Reset()
	if err := WriteReadFile(&b, "src/a.py"); err != nil {
		t.Fatal(err)
	}
	op, data, err := ReadCall(&b)
	if err != nil || !IsReadFile(op) || string(data) != "src/a.py" {
		t.Fatalf("read_file：%d %q %v", op, data, err)
	}
}

func TestReadCallRejects(t *testing.T) {
	for name, frame := range map[string][]byte{
		"未知操作":    {9, 0, 0, 0, 0},
		"超长":      {OpExec, 0x7f, 0, 0, 0},
		"非法读文件路径": append([]byte{readFile, 0, 0, 0, 5}, "../x\x00"...),
	} {
		if _, _, err := ReadCall(bytes.NewReader(frame)); err == nil {
			t.Errorf("%s 应当被拒绝", name)
		}
	}
	if err := WriteCall(&bytes.Buffer{}, readFile, nil); err == nil {
		t.Error("WriteCall 不能发 read_file")
	}
}

func TestGuestPathAndValidate(t *testing.T) {
	for _, p := range []string{"/work/a.py", "/tmp/x/y", "/work/repo/src/m.py"} {
		if err := GuestPath(p); err != nil {
			t.Errorf("%s 应当允许：%v", p, err)
		}
	}
	for _, p := range []string{"/etc/passwd", "work/a", "/work/../etc/x", "/work", "/workx/a", ""} {
		if err := GuestPath(p); err == nil {
			t.Errorf("%s 应当拒绝", p)
		}
	}
	bad := []ExecRequest{{}, {Cmd: []string{"ls"}}, {Cmd: []string{"ls"}, TimeoutMS: 1, Dir: "rel"}, {Cmd: []string{"ls"}, TimeoutMS: 1, Env: []string{"=x"}}}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%+v 应当不合法", r)
		}
	}
	ok := ExecRequest{Cmd: []string{"ls"}, TimeoutMS: 1, Dir: "/work", Env: []string{"A=1"}}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
}
