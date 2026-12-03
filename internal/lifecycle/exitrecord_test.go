package lifecycle

import (
	"testing"
	"tianshu/internal/acb"
)

func TestReopenExitRecords(t *testing.T) {
	dir := t.TempDir()
	old := new(Manager)
	if err := old.EnableExitRecords(dir); err != nil {
		t.Fatal(err)
	}
	for gen, want := range []int{0, 17} {
		cmd, err := old.agentCommand("a-1", gen, []string{"sh", "-c", "exit \"$1\"", "agent", []string{"0", "17"}[gen]})
		if err != nil {
			t.Fatal(err)
		}
		err = cmd.Run()
		if (err == nil) != (want == 0) {
			t.Fatalf("unexpected wait: %v", err)
		}
	}
	restarted := new(Manager)
	if err := restarted.EnableExitRecords(dir); err != nil {
		t.Fatal(err)
	}
	for gen, want := range []string{"done", "crash", "unknown"} {
		code, reason := restarted.recordedExit(&acb.ACB{ID: "a-1", Restarts: gen})
		if reason != want || code != []int{0, 17, -1}[gen] {
			t.Errorf("generation %d: %d %s", gen, code, reason)
		}
	}
}
