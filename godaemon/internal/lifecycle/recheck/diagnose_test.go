package recheck

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type stubScreens struct {
	stillBusy  bool
	reply      string
	replyOK    bool
	evidence   observed.Evidence
	compacting bool
}

func (stubScreens) AgyBlockingDialog(string) bool     { return false }
func (stubScreens) AgyShortcutsHelpOpen(string) bool  { return false }
func (stubScreens) AgyFeedbackSurveyOpen(string) bool { return false }
func (s stubScreens) PaneStillBusy(string) bool       { return s.stillBusy }
func (s stubScreens) ExtractReply(string, string) (string, bool) {
	return s.reply, s.replyOK
}
func (s stubScreens) ClaudeIdleEvidence(ports.RunID, string, *uint32) observed.Evidence {
	return s.evidence
}
func (s stubScreens) CompactingSince(ports.RunID) bool { return s.compacting }

func sample(text string, status herdr.AgentStatus) Sample {
	st := status
	return Sample{Screen: herdr.PaneRead{Text: text, Format: "text", Revision: 1}, Status: &st}
}

func diagnoseIdle(t *testing.T, cx Context, s Sample, sc stubScreens) {
	t.Helper()
	if got := Diagnose(cx, s, s, s.Screen.Text, sc); got != found(Idle, "empty_composer") {
		t.Fatalf("baseline must be idle: %+v", got)
	}
}

func TestEachBusySignalKeepsTheDiagnosisOffIdle(t *testing.T) {
	t.Parallel()
	cx := Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32)}
	idle := sample(claudeIdle, herdr.StatusIdle)
	base := stubScreens{evidence: observed.EvidenceIdle}
	diagnoseIdle(t, cx, idle, base)
	turn := "t1"
	for name, c := range map[string]struct {
		cx     Context
		first  Sample
		last   Sample
		screen stubScreens
		want   Finding
	}{
		"a yes/no question":         {cx, sample("Overwrite the file? (y/n)\n", herdr.StatusIdle), sample("Overwrite the file? (y/n)\n", herdr.StatusIdle), base, found(Blocked, "answerable_prompt")},
		"claude still busy":         {cx, idle, idle, stubScreens{stillBusy: true, evidence: observed.EvidenceIdle}, found(Working, "foreground_activity")},
		"claude working evidence":   {cx, idle, idle, stubScreens{evidence: observed.EvidenceWorking}, found(Working, "foreground_activity")},
		"tool progress on a turn":   {Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32), Turn: &turn}, idle, idle, stubScreens{evidence: observed.EvidenceIdle, reply: "Running tests…", replyOK: true}, found(Working, "foreground_activity")},
		"background jobs":           {Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32), Background: 1}, idle, idle, base, found(Background, "background_work")},
		"a different format":        {cx, idle, Sample{Screen: herdr.PaneRead{Text: claudeIdle, Format: "ansi", Revision: 1}, Status: idle.Status}, base, found(Working, "activity_changed")},
		"a different agy live read": {Context{RunID: "r", Kind: "agy"}, withLive(sample(agyIdleScreen, herdr.StatusIdle), "idle"), withLive(sample(agyIdleScreen, herdr.StatusIdle), "tool_use"), stubScreens{}, found(Working, "activity_changed")},
	} {
		if got := Diagnose(c.cx, c.first, c.last, c.last.Screen.Text, c.screen); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	turnIdle := Diagnose(Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32), Turn: &turn}, idle, idle, idle.Screen.Text, base)
	if turnIdle != found(TurnOpen, "turn_unconfirmed") {
		t.Fatalf("without tool progress an open turn is turn_unconfirmed: %+v", turnIdle)
	}
	unready := Diagnose(Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32), Background: 1}, sample("Loading\n", herdr.StatusIdle), sample("Loading\n", herdr.StatusIdle), "Loading\n", base)
	if unready != found(Unreadable, "missing_composer") {
		t.Fatalf("background jobs never hide a missing composer: %+v", unready)
	}
	if got := Diagnose(cx, sample("", herdr.StatusIdle), sample("", herdr.StatusIdle), "", base); got.Outcome == Blocked {
		t.Fatalf("a blank screen is not an answerable prompt: %+v", got)
	}
}

func TestAgyIgnoresTheClaudeSpinnerCheck(t *testing.T) {
	t.Parallel()
	agy := withLive(sample(agyIdleScreen, herdr.StatusIdle), "idle")
	if got := Diagnose(Context{RunID: "r", Kind: "agy"}, agy, agy, agyIdleScreen, stubScreens{stillBusy: true}); got != found(Idle, "empty_composer") {
		t.Fatalf("agy is judged by its own screen and live state, not the claude spinner: %+v", got)
	}
}

func withLive(s Sample, state string) Sample {
	s.AgyLive = &agybusy.LiveState{AgentState: state}
	return s
}

const agyIdleScreen = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · Gemini\n"

func TestAMissingClaudeParserCountsAsBusy(t *testing.T) {
	t.Parallel()
	spinner := "❯ Work\n✻ Drizzling… (1m 24s · ↓ 6.2k tokens · esc to interrupt)\n──────\n❯\n──────\n"
	unwired := DefaultScreens{}
	if !unwired.PaneStillBusy(spinner) || !unwired.PaneStillBusy(claudeIdle) {
		t.Fatal("an unwired claude parser must never let a screen pass as idle")
	}
	wired := DefaultScreens{ClaudeParser: claude.NewParser()}
	if !wired.PaneStillBusy(spinner) || wired.PaneStillBusy(claudeIdle) {
		t.Fatal("the wired parser still tells the spinner from an idle screen")
	}
	s := sample(spinner, herdr.StatusIdle)
	cx := Context{RunID: "r", Kind: "claude", KnownJobs: new(uint32)}
	got := Diagnose(cx, s, s, spinner, screensWith(unwired))
	if got.Outcome == Idle || !strings.Contains(got.Reason, "foreground") {
		t.Fatalf("nil parser + claude spinner must not be idle: %+v", got)
	}
}

type idleEvidence struct{ DefaultScreens }

func (idleEvidence) ClaudeIdleEvidence(ports.RunID, string, *uint32) observed.Evidence {
	return observed.EvidenceIdle
}
func (idleEvidence) CompactingSince(ports.RunID) bool { return false }

func screensWith(d DefaultScreens) Screens { return idleEvidence{d} }
