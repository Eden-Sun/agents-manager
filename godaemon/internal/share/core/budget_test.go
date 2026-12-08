package core

import "testing"

func TestTruncatedCountIsFullEvenWhenTheBytesAreSmall(t *testing.T) {
	if !(Measured{Truncated: true}).Full() {
		t.Fatal("a walk that stopped early is a lower bound and counts as full")
	}
	if (Measured{WorkspaceBytes: SandboxMaxBytes - 1}).Full() {
		t.Fatal("one byte under the budget is not full")
	}
}

func TestAddSaturatingNeverWraps(t *testing.T) {
	if got := addSaturating(^uint64(0), 1); got != ^uint64(0) {
		t.Fatalf("wrapped to %d", got)
	}
}
