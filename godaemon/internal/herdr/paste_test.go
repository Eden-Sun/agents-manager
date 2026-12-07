package herdr

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAgentStatusUnknownStringsAndFold(t *testing.T) {
	var s AgentStatus
	if err := json.Unmarshal([]byte(`"blocked"`), &s); err != nil || s != StatusBlocked {
		t.Fatalf("blocked: %v %v", s, err)
	}
	if err := json.Unmarshal([]byte(`"hibernating"`), &s); err != nil || s != StatusUnknown {
		t.Fatalf("future status must map to unknown: %v %v", s, err)
	}
	if err := json.Unmarshal([]byte(`7`), &s); err == nil {
		t.Fatal("non-string status must fail to parse")
	}
	if StatusDone.Normalized() != StatusIdle || StatusWorking.Normalized() != StatusWorking {
		t.Fatal("done normalizes to idle, others unchanged")
	}
	cases := []struct {
		agent  string
		status AgentStatus
		launch bool
		want   AgentStatus
	}{
		{"codex", StatusUnknown, false, StatusIdle},
		{"codex", StatusUnknown, true, StatusUnknown},
		{"claude", StatusUnknown, false, StatusUnknown},
		{"codex", StatusWorking, false, StatusWorking},
		{"", StatusUnknown, false, StatusUnknown},
	}
	for _, c := range cases {
		if got := FoldCodexUnknown(c.agent, c.status, c.launch); got != c.want {
			t.Fatalf("fold(%q,%s,%v)=%s want %s", c.agent, c.status, c.launch, got, c.want)
		}
	}
}

func TestNbspToSpace(t *testing.T) {
	got := NbspToSpace(PaneRead{Text: "❯ hi"})
	if got.Text != "❯ hi" {
		t.Fatalf("got %q", got.Text)
	}
}

func TestFoldNewlines(t *testing.T) {
	if got := FoldNewlines("plain text"); got != "plain text" {
		t.Fatal(got)
	}
	if got := FoldNewlines("a\nb\r\n\n  c\td  "); got != "a b c d" {
		t.Fatalf("got %q", got)
	}
}

func TestSplitPasteRoundTripsAndPrefersNewlines(t *testing.T) {
	if got := SplitPaste("aaaa\nbbbb\n", 6); strings.Join(got, "|") != "aaaa\n|bbbb\n" {
		t.Fatalf("newline split: %q", got)
	}
	long := strings.Repeat("é", 10)
	pieces := SplitPaste(long, 5)
	for _, p := range pieces {
		if len(p) > 5 || !utf8.ValidString(p) {
			t.Fatalf("bad piece %q", p)
		}
	}
	if strings.Join(pieces, "") != long {
		t.Fatal("pieces must rejoin to the original")
	}
	if len(SplitPaste("", 5)) != 0 {
		t.Fatal("empty text has no pieces")
	}
}

func TestFitCommandLineTrimsLongestArgument(t *testing.T) {
	args := FitCommandLine([]string{"--persona", strings.Repeat("x", 1200)})
	total := 0
	for _, a := range args {
		total += len(a) + 3
	}
	if total > MaxCommandBytes {
		t.Fatalf("still %d bytes", total)
	}
	if !strings.HasSuffix(args[1], trimMark) || args[0] != "--persona" {
		t.Fatalf("trim shape wrong: %q", args[1][len(args[1])-20:])
	}
}

func TestFitCommandLineGivesUpWhenTooLittleToKeep(t *testing.T) {
	in := make([]string, 30)
	for i := range in {
		in[i] = strings.Repeat("y", 30)
	}
	got := FitCommandLine(append([]string(nil), in...))
	for i := range in {
		if got[i] != in[i] {
			t.Fatalf("arg %d changed although under 40 bytes could be kept", i)
		}
	}
}

func TestCommandThatOnlyJustOvershootsStillConverges(t *testing.T) {
	flag := "--append-system-prompt"
	for _, overshoot := range []int{1, 2, 3, 4, 15, 16, 40} {
		valueLen := MaxCommandBytes + overshoot - (len(flag) + 3) - 3
		args := FitCommandLine([]string{flag, strings.Repeat("x", valueLen)})
		total := 0
		for _, a := range args {
			total += len(a) + 3
		}
		if total > MaxCommandBytes {
			t.Fatalf("overshoot %d: still %d bytes", overshoot, total)
		}
		if args[0] != flag || len(args[1]) >= valueLen {
			t.Fatalf("overshoot %d: value did not shrink or flag changed", overshoot)
		}
	}
}

func TestSplitPasteCutsAfterFittingLineBeforeLongLine(t *testing.T) {
	pieces := SplitPaste("short\n"+strings.Repeat("x", 250), 100)
	if len(pieces) < 2 || pieces[0] != "short\n" {
		t.Fatalf("fitting line must be cut after its newline, got %q", pieces)
	}
	for _, p := range pieces {
		if len(p) > 100 || p == "" {
			t.Fatalf("bad piece %d bytes", len(p))
		}
	}
	if strings.Join(pieces, "") != "short\n"+strings.Repeat("x", 250) {
		t.Fatal("pieces must rejoin to the original")
	}
}
