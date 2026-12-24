package ports

import "testing"

func TestJudgePaneOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ours   PaneIdentity
		theirs PaneIdentity
		want   PaneOwnership
	}{
		{"session equal", PaneIdentity{NativeSessionID: "s1"}, PaneIdentity{NativeSessionID: "s1"}, PaneOwnershipOwn},
		{"session equal wins over terminal change", PaneIdentity{NativeSessionID: "s1", TerminalID: "t1"}, PaneIdentity{NativeSessionID: "s1", TerminalID: "t2"}, PaneOwnershipOwn},
		{"terminal and name equal", PaneIdentity{TerminalID: "t1", AgentName: "n1"}, PaneIdentity{TerminalID: "t1", AgentName: "n1"}, PaneOwnershipOwn},
		{"terminal equal without names", PaneIdentity{TerminalID: "t1"}, PaneIdentity{TerminalID: "t1"}, PaneOwnershipOwn},
		{"terminal and name equal win over session change", PaneIdentity{NativeSessionID: "s1", TerminalID: "t1", AgentName: "n1"}, PaneIdentity{NativeSessionID: "s2", TerminalID: "t1", AgentName: "n1"}, PaneOwnershipOwn},
		{"session conflict wins over terminal equal when name differs", PaneIdentity{NativeSessionID: "s1", TerminalID: "t1", AgentName: "n1"}, PaneIdentity{NativeSessionID: "s2", TerminalID: "t1", AgentName: "n2"}, PaneOwnershipForeign},
		{"terminal equal wins over name change", PaneIdentity{TerminalID: "t1", AgentName: "n1"}, PaneIdentity{TerminalID: "t1", AgentName: "n2"}, PaneOwnershipOwn},
		{"name equal without session or terminal", PaneIdentity{AgentName: "n1"}, PaneIdentity{AgentName: "n1", NativeSessionID: "s9", TerminalID: "t9"}, PaneOwnershipOwn},
		{"session differs", PaneIdentity{NativeSessionID: "s1"}, PaneIdentity{NativeSessionID: "s2"}, PaneOwnershipForeign},
		{"session differs even when name equal", PaneIdentity{NativeSessionID: "s1", AgentName: "n1"}, PaneIdentity{NativeSessionID: "s2", AgentName: "n1"}, PaneOwnershipForeign},
		{"terminal differs", PaneIdentity{TerminalID: "t1"}, PaneIdentity{TerminalID: "t2"}, PaneOwnershipForeign},
		{"terminal changed by herdr restart but name equal", PaneIdentity{TerminalID: "t1", AgentName: "n1"}, PaneIdentity{TerminalID: "t2", AgentName: "n1"}, PaneOwnershipOwn},
		{"terminal and name both differ", PaneIdentity{TerminalID: "t1", AgentName: "n1"}, PaneIdentity{TerminalID: "t2", AgentName: "n2"}, PaneOwnershipForeign},
		{"session rotated in the same terminal without a name", PaneIdentity{NativeSessionID: "s1", TerminalID: "t1"}, PaneIdentity{NativeSessionID: "s2", TerminalID: "t1"}, PaneOwnershipForeign},
		{"name differs", PaneIdentity{AgentName: "n1"}, PaneIdentity{AgentName: "n2", NativeSessionID: "s9"}, PaneOwnershipForeign},
		{"pane only", PaneIdentity{PaneID: "p1"}, PaneIdentity{PaneID: "p1", NativeSessionID: "s9", TerminalID: "t9", AgentName: "n9"}, PaneOwnershipUncertain},
		{"our session known theirs unreported", PaneIdentity{NativeSessionID: "s1"}, PaneIdentity{AgentName: "n9"}, PaneOwnershipUncertain},
		{"nothing recorded", PaneIdentity{}, PaneIdentity{}, PaneOwnershipUncertain},
		{"whitespace is trimmed", PaneIdentity{NativeSessionID: " s1 ", AgentName: " n1 "}, PaneIdentity{NativeSessionID: "s1", AgentName: "n1"}, PaneOwnershipOwn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := JudgePaneOwnership(tc.ours, tc.theirs); got != tc.want {
				t.Fatalf("JudgePaneOwnership(%+v, %+v) = %v, want %v", tc.ours, tc.theirs, got, tc.want)
			}
		})
	}
}

func TestProvenPaneOwnershipStrongRejectsNameOnlyProof(t *testing.T) {
	t.Parallel()
	ours := PaneIdentity{AgentName: "n1"}
	theirs := PaneIdentity{AgentName: "n1"}
	if !ProvenPaneOwnership(ours, theirs, false) {
		t.Fatal("name equality proves ownership when strong proof is not required")
	}
	if ProvenPaneOwnership(ours, theirs, true) {
		t.Fatal("name equality alone must not count as strong proof")
	}
	withTerminal := PaneIdentity{AgentName: "n2", TerminalID: "t1"}
	if !ProvenPaneOwnership(PaneIdentity{TerminalID: "t1"}, withTerminal, true) {
		t.Fatal("an equal terminal id is strong proof")
	}
}

func TestPaneSessionElsewhereAndPresent(t *testing.T) {
	t.Parallel()
	agents := []PaneIdentity{{PaneID: "p1", NativeSessionID: "s1"}, {PaneID: "p2", NativeSessionID: "s2"}}
	if !PaneSessionElsewhere("s2", "p1", agents) {
		t.Fatal("s2 lives in p2, not in p1")
	}
	if PaneSessionElsewhere("s1", "p1", agents) {
		t.Fatal("s1 lives in p1 itself")
	}
	if PaneSessionElsewhere("", "p1", agents) {
		t.Fatal("an unrecorded session is never elsewhere")
	}
	if !PaneSessionPresent("s1", agents) || PaneSessionPresent("s3", agents) {
		t.Fatal("presence must follow the recorded session")
	}
}
