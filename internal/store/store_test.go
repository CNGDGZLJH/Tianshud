package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"tianshu/internal/acb"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sample(id string) *acb.ACB {
	return &acb.ACB{
		ID: id, Role: "coder", State: acb.Ready,
		Created: time.Now(), Updated: time.Now(),
		Quota: acb.Quota{CPUWeight: 100, MemMax: 1 << 30},
		Usage: acb.Usage{PromptTokens: 42},
	}
}

func TestPutGetACB(t *testing.T) {
	s := open(t)
	a := sample("a-1")
	if err := s.PutACB(a); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetACB("a-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != "coder" || got.Quota.MemMax != 1<<30 || got.Usage.PromptTokens != 42 {
		t.Fatalf("roundtrip lost fields: %+v", got)
	}
	// UPSERT：同 id 再写不报错，字段被覆盖
	a.State = acb.Thinking
	if err := s.PutACB(a); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetACB("a-1")
	if got.State != acb.Thinking {
		t.Fatalf("upsert failed: %v", got.State)
	}
	if _, err := s.GetACB("a-404"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want ErrNoRows, got %v", err)
	}
}

func TestListACB(t *testing.T) {
	s := open(t)
	for _, id := range []string{"a-2", "a-1", "a-3"} {
		if err := s.PutACB(sample(id)); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListACB()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].ID != "a-1" {
		t.Fatalf("list: %+v", all)
	}
}

func TestTransitionsAppendOnly(t *testing.T) {
	s := open(t)
	if err := s.AppendTransition("a-1", acb.New, acb.Ready, "spawn"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendTransition("a-1", acb.Ready, acb.Thinking, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendTransition("a-2", acb.New, acb.Exited, "quick"); err != nil {
		t.Fatal(err)
	}
	ts, err := s.Transitions("a-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].To != acb.Ready || ts[1].Reason != "" || ts[0].Seq >= ts[1].Seq {
		t.Fatalf("history wrong: %+v", ts)
	}
}

func TestCheckpoints(t *testing.T) {
	s := open(t)
	if _, err := s.LastCheckpoint("a-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want ErrNoRows, got %v", err)
	}
	if err := s.SaveCheckpoint("a-1", 3, `{"ctx":"..."}`); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCheckpoint("a-1", 5, `{"ctx":"later"}`); err != nil {
		t.Fatal(err)
	}
	c, err := s.LastCheckpoint("a-1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Step != 5 {
		t.Fatalf("want step 5, got %d", c.Step)
	}
}

func TestNextSeq(t *testing.T) {
	s := open(t)
	for want := 1; want <= 3; want++ {
		v, err := s.NextSeq("agent_seq")
		if err != nil {
			t.Fatal(err)
		}
		if v != want {
			t.Fatalf("want %d, got %d", want, v)
		}
	}
	// 不同键互不干扰
	v, err := s.NextSeq("task_seq")
	if err != nil || v != 1 {
		t.Fatalf("task_seq: %d, %v", v, err)
	}
}
