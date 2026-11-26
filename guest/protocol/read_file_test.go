package protocol

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestReadFileRequest(t *testing.T) {
	var wire bytes.Buffer
	name := "src/第一行\n第二行"
	if err := WriteReadFile(&wire, name); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadFileRequest(&wire); err != nil || got != name {
		t.Fatalf("路径 %q，错误 %v", got, err)
	}
	for _, name := range []string{"", ".", "/etc/passwd", "../doc", "a//b", "a\\b", "a\x00b", strings.Repeat("a", 4097)} {
		if err := WriteReadFile(&wire, name); err == nil || wire.Len() != 0 {
			t.Fatalf("应在发送前拒绝 %q", name)
		}
	}
	for _, frame := range []string{"", "\x02\x00\x00\x00\x00", "\x01\x00\x00\x10\x01", "\x01\x00\x00\x00\x02x", "\x01\x00\x00\x00\x02.."} {
		if _, err := ReadFileRequest(strings.NewReader(frame)); err == nil {
			t.Errorf("接受了非法请求 %x", frame)
		}
	}
}

func TestFileReply(t *testing.T) {
	for _, data := range [][]byte{nil, {0, 255, '\n'}, bytes.Repeat([]byte{7}, MaxFileBytes)} {
		var wire bytes.Buffer
		if err := WriteFileReply(&wire, data); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadFileReply(&wire); err != nil || !bytes.Equal(data, got) {
			t.Fatalf("回复 %d 字节，错误 %v", len(got), err)
		}
	}
	var wire bytes.Buffer
	if err := WriteFileReply(&wire, make([]byte, MaxFileBytes+1)); err == nil || wire.Len() != 0 {
		t.Fatal("发送了超限结果")
	}
	if err := WriteFileFailure(&wire); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadFileReply(&wire); !errors.Is(err, ErrReadFile) || len(data) != 0 {
		t.Fatalf("未识别 guest 读取失败：%v", err)
	}
	for _, frame := range []string{"\x00\x00\x10\x00\x01", "\x00\x00\x00\x00\x02x", "\xff\x00\x00\x00\x00"} {
		if got, err := ReadFileReply(strings.NewReader(frame)); err == nil || len(got) != 0 {
			t.Fatalf("接受了失败或损坏的结果 %x", frame)
		}
	}
}
