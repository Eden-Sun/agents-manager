package recheck

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	agyRule         = "────────────────────────────────────────"
	agySwitchInStep = "Antigravity CLI\n● Switch model?\n● 1. Yes, switch to X\n● 2. No, go back\nRunning command... 18s\n" + agyRule + "\n>\n" + agyRule + "\n? for shortcuts · Gemini\n"
	claudeYesNo     = "❯ Work\n⏺ Overwrite the file? (y/n)\n"
	claudeLoginText = "──────────────\n❯ select login method\n  1. Claude account with subscription\n──────────────\n"
	claudeSpinner   = "❯ Work\n✻ Drizzling… (12s · esc to interrupt)\n──────\n❯\n──────\n"
	toolRunning     = "Running the test suite…"
	agyStepsRunning = "● Edited 1 file (a.rs)\n3/9 steps · 1 skipped\n  ✓ Read the spec\n> 3. Run the tests\n  4. [ ] Update docs\nRunning command... 18s\n" + agyRule + "\n>\n" + agyRule + "\n? for shortcuts · Gemini\n"
	codexCompacting = "› go\n\n• Compacting conversation…\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"
)

type stubScreens struct {
	dialog, help, survey bool
	busy, compacting     bool
	reply                *string
	evidence             observed.Evidence
	evidenceCalls        int
}

func (s *stubScreens) AgyBlockingDialog(string) bool     { return s.dialog }
func (s *stubScreens) AgyShortcutsHelpOpen(string) bool  { return s.help }
func (s *stubScreens) AgyFeedbackSurveyOpen(string) bool { return s.survey }
func (s *stubScreens) PaneStillBusy(string) bool         { return s.busy }
func (s *stubScreens) CompactingSince(ports.RunID) bool  { return s.compacting }
func (s *stubScreens) ExtractReply(string, string) (string, bool) {
	if s.reply == nil {
		return "", false
	}
	return *s.reply, true
}
func (s *stubScreens) ClaudeIdleEvidence(ports.RunID, string, *uint32) observed.Evidence {
	s.evidenceCalls++
	return s.evidence
}

func idleScreenOf(kind string) string {
	return map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle, "agy": agyIdle}[kind]
}

func sampleOf(text string, st herdr.AgentStatus) Sample {
	return Sample{Screen: herdr.PaneRead{PaneID: "p1", Source: "visible", Format: "text", Text: text, Revision: 1}, Status: &st}
}

func diagnoseStill(cx Context, text string, st herdr.AgentStatus, s Screens) Finding {
	sample := sampleOf(text, st)
	return Diagnose(cx, sample, sample, text, s)
}

func TestDiagnoseReadsAQuietPaneAsIdleOnlyWhenNothingSaysOtherwise(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"claude", "codex", "grok", "agy"} {
		s := &stubScreens{evidence: observed.EvidenceIdle}
		got := diagnoseStill(Context{RunID: "r", Kind: kind}, idleScreenOf(kind), herdr.StatusIdle, s)
		if got != (Finding{Idle, "empty_composer"}) {
			t.Fatalf("%s: %+v", kind, got)
		}
		if (s.evidenceCalls != 0) != (kind == "claude") {
			t.Fatalf("%s: claude evidence asked %d times", kind, s.evidenceCalls)
		}
	}
}

func TestEachBusySignalAloneKeepsAPaneFromReadingIdle(t *testing.T) {
	t.Parallel()
	turn := "t1"
	running := toolRunning
	plain := "Done."
	for _, c := range []struct {
		name   string
		kind   string
		screen string
		cx     Context
		s      stubScreens
		want   Finding
	}{
		{"spinner on a codex pane", "codex", codexIdle, Context{}, stubScreens{busy: true}, Finding{Working, "foreground_activity"}},
		{"spinner on a grok pane", "grok", grokIdle, Context{}, stubScreens{busy: true}, Finding{Working, "foreground_activity"}},
		{"spinner on a claude pane", "claude", claudeIdle, Context{}, stubScreens{busy: true, evidence: observed.EvidenceIdle}, Finding{Working, "foreground_activity"}},
		{"agy does not use the spinner check", "agy", agyIdle, Context{}, stubScreens{busy: true}, Finding{Idle, "empty_composer"}},
		{"compaction mark", "codex", codexIdle, Context{}, stubScreens{compacting: true}, Finding{Working, "foreground_activity"}},
		{"compaction mark on agy", "agy", agyIdle, Context{}, stubScreens{compacting: true}, Finding{Working, "foreground_activity"}},
		{"compaction on the screen", "codex", codexCompacting, Context{}, stubScreens{}, Finding{Working, "foreground_activity"}},
		{"compaction on an agy screen", "agy", agyIdle + "Compacting conversation...\n", Context{}, stubScreens{}, Finding{Working, "foreground_activity"}},
		{"agy steps still running", "agy", agyStepsRunning, Context{}, stubScreens{}, Finding{Working, "foreground_activity"}},
		{"claude evidence says working", "claude", claudeIdle, Context{}, stubScreens{evidence: observed.EvidenceWorking}, Finding{Working, "foreground_activity"}},
		{"claude evidence unknown", "claude", claudeIdle, Context{}, stubScreens{evidence: observed.EvidenceUnknown}, Finding{Working, "status_unconfirmed"}},
		{"claude evidence is ignored for codex", "codex", codexIdle, Context{}, stubScreens{evidence: observed.EvidenceWorking}, Finding{Idle, "empty_composer"}},
		{"tool progress during a turn", "codex", codexIdle, Context{Turn: &turn}, stubScreens{reply: &running}, Finding{Working, "foreground_activity"}},
		{"a finished reply during a turn", "codex", codexIdle, Context{Turn: &turn}, stubScreens{reply: &plain}, Finding{TurnOpen, "turn_unconfirmed"}},
		{"no reply during a turn", "codex", codexIdle, Context{Turn: &turn}, stubScreens{}, Finding{TurnOpen, "turn_unconfirmed"}},
		{"tool progress without a turn", "codex", codexIdle, Context{}, stubScreens{reply: &running}, Finding{Idle, "empty_composer"}},
		{"background jobs", "codex", codexIdle, Context{Background: 1}, stubScreens{}, Finding{Background, "background_work"}},
		{"background jobs behind a draft", "claude", claudeDraft, Context{Background: 1}, stubScreens{evidence: observed.EvidenceIdle}, Finding{Background, "background_work"}},
		{"background jobs without a composer", "agy", agyDead, Context{Background: 3}, stubScreens{}, Finding{Unreadable, "missing_composer"}},
		{"no background jobs", "codex", codexIdle, Context{Background: 0}, stubScreens{}, Finding{Idle, "empty_composer"}},
		{"agy hold", "agy", agyIdle, Context{AgyHeld: true}, stubScreens{}, Finding{Working, "foreground_activity"}},
		{"agy hold is ignored for codex", "codex", codexIdle, Context{AgyHeld: true}, stubScreens{}, Finding{Idle, "empty_composer"}},
	} {
		cx := c.cx
		cx.RunID, cx.Kind = "r", c.kind
		s := c.s
		if got := diagnoseStill(cx, c.screen, herdr.StatusIdle, &s); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestIdleNeedsAStatusThatAgreesWithTheScreen(t *testing.T) {
	t.Parallel()
	unconfirmed, idle := Finding{Working, "status_unconfirmed"}, Finding{Idle, "empty_composer"}
	for _, c := range []struct {
		kind     string
		status   herdr.AgentStatus
		evidence observed.Evidence
		want     Finding
	}{
		{"codex", herdr.StatusIdle, observed.EvidenceUnknown, idle},
		{"codex", herdr.StatusWorking, observed.EvidenceIdle, unconfirmed},
		{"codex", herdr.StatusBlocked, observed.EvidenceIdle, unconfirmed},
		{"codex", herdr.StatusUnknown, observed.EvidenceIdle, unconfirmed},
		{"grok", herdr.StatusWorking, observed.EvidenceIdle, unconfirmed},
		{"agy", herdr.StatusWorking, observed.EvidenceIdle, unconfirmed},
		{"claude", herdr.StatusIdle, observed.EvidenceIdle, idle},
		{"claude", herdr.StatusIdle, observed.EvidenceUnknown, unconfirmed},
		{"claude", herdr.StatusWorking, observed.EvidenceIdle, idle},
		{"claude", herdr.StatusWorking, observed.EvidenceUnknown, unconfirmed},
		{"claude", herdr.StatusBlocked, observed.EvidenceIdle, unconfirmed},
		{"claude", herdr.StatusUnknown, observed.EvidenceIdle, unconfirmed},
	} {
		s := &stubScreens{evidence: c.evidence}
		if got := diagnoseStill(Context{RunID: "r", Kind: c.kind}, idleScreenOf(c.kind), c.status, s); got != c.want {
			t.Errorf("%s %s %v: got %+v, want %+v", c.kind, c.status, c.evidence, got, c.want)
		}
	}
	for _, kind := range []string{"claude", "codex", "grok", "agy"} {
		sample := sampleOf(idleScreenOf(kind), herdr.StatusIdle)
		sample.Status = nil
		if got := Diagnose(Context{RunID: "r", Kind: kind}, sample, sample, idleScreenOf(kind), &stubScreens{evidence: observed.EvidenceIdle}); got != unconfirmed {
			t.Errorf("%s without a herdr status: %+v", kind, got)
		}
	}
}

func TestEachBlockingSignalAloneBlocks(t *testing.T) {
	t.Parallel()
	if !observed.Menu(agySwitchInStep) || tuiprompts.ScreenHasAnswerablePrompt(agySwitchInStep) || tuiprompts.StuckAtLogin(agySwitchInStep) {
		t.Fatal("fixture: the dialog inside the agy step list must be seen by Menu alone")
	}
	if observed.Menu(claudeYesNo) || !tuiprompts.ScreenHasAnswerablePrompt(claudeYesNo) || tuiprompts.StuckAtLogin(claudeYesNo) {
		t.Fatal("fixture: the y/n question must be seen by ScreenHasAnswerablePrompt alone")
	}
	if !tuiprompts.StuckAtLogin(claudeLoginText) || tuiprompts.ScreenHasAnswerablePrompt(claudeLoginText) {
		t.Fatal("fixture: the login text in the composer must be seen as a login menu, not as an answerable prompt")
	}
	for _, c := range []struct {
		name, kind, screen string
		s                  stubScreens
		want               Finding
	}{
		{"menu", "agy", agySwitchInStep, stubScreens{}, Finding{Blocked, "answerable_prompt"}},
		{"answerable prompt", "claude", claudeYesNo, stubScreens{evidence: observed.EvidenceIdle}, Finding{Blocked, "answerable_prompt"}},
		{"login menu", "claude", claudeLoginText, stubScreens{evidence: observed.EvidenceIdle}, Finding{Blocked, "answerable_prompt"}},
		{"permission prompt", "claude", claudePermPrompt, stubScreens{evidence: observed.EvidenceIdle}, Finding{Blocked, "answerable_prompt"}},
		{"agy dialog", "agy", agyIdle, stubScreens{dialog: true}, Finding{Blocked, "answerable_prompt"}},
		{"agy shortcuts help", "agy", agyIdle, stubScreens{help: true}, Finding{Blocked, "answerable_prompt"}},
		{"agy feedback survey", "agy", agyIdle, stubScreens{survey: true}, Finding{Blocked, "answerable_prompt"}},
		{"agy dialogs are not asked for codex", "codex", codexIdle, stubScreens{dialog: true, help: true, survey: true}, Finding{Idle, "empty_composer"}},
		{"an empty screen is not a prompt", "claude", "", stubScreens{evidence: observed.EvidenceIdle}, Finding{Unreadable, "missing_composer"}},
		{"a blank screen is not a prompt", "codex", "  \n \n", stubScreens{}, Finding{Unreadable, "missing_composer"}},
	} {
		s := c.s
		if got := diagnoseStill(Context{RunID: "r", Kind: c.kind}, c.screen, herdr.StatusIdle, &s); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	busy := &stubScreens{busy: true, compacting: true}
	if got := diagnoseStill(Context{RunID: "r", Kind: "agy", Background: 2, AgyHeld: true}, agySwitchInStep, herdr.StatusWorking, busy); got != (Finding{Blocked, "answerable_prompt"}) {
		t.Fatalf("a prompt wins over every busy signal: %+v", got)
	}
}

func TestSamplesAreTheSameOnlyWhenEveryFieldAgrees(t *testing.T) {
	t.Parallel()
	idle, working := herdr.StatusIdle, herdr.StatusWorking
	live := agybusy.LiveState{AgentState: "idle"}
	base := Sample{Screen: herdr.PaneRead{Text: agyIdle, Revision: 1, Format: "text"}, Status: &idle, AgyLive: &live}
	same := base
	st, lv := herdr.StatusIdle, agybusy.LiveState{AgentState: "idle"}
	same.Status, same.AgyLive = &st, &lv
	if !base.SameAs(same) {
		t.Fatal("equal values behind different pointers are the same sample")
	}
	bare := Sample{Screen: base.Screen}
	if !bare.SameAs(Sample{Screen: base.Screen}) {
		t.Fatal("two samples without status or live state are the same")
	}
	moved := agybusy.LiveState{AgentState: "idle", ReportedAt: 9}
	for name, mutate := range map[string]func(*Sample){
		"text":             func(s *Sample) { s.Screen.Text += " " },
		"revision":         func(s *Sample) { s.Screen.Revision = 2 },
		"format":           func(s *Sample) { s.Screen.Format = "ansi" },
		"status":           func(s *Sample) { s.Status = &working },
		"status gone":      func(s *Sample) { s.Status = nil },
		"live state":       func(s *Sample) { s.AgyLive = &moved },
		"live state gone":  func(s *Sample) { s.AgyLive = nil },
		"live state tasks": func(s *Sample) { s.AgyLive = &agybusy.LiveState{AgentState: "idle", TaskCount: 1} },
	} {
		other := base
		mutate(&other)
		if base.SameAs(other) || other.SameAs(base) {
			t.Errorf("%s: a changed %s is activity", name, name)
		}
		s := &stubScreens{}
		if got := Diagnose(Context{RunID: "r", Kind: "agy"}, base, other, agyIdle, s); got != (Finding{Working, "activity_changed"}) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	if got := Diagnose(Context{RunID: "r", Kind: "agy"}, base, same, agyIdle, &stubScreens{}); got != (Finding{Idle, "empty_composer"}) {
		t.Fatalf("an unchanged agy pane with an idle live state: %+v", got)
	}
}

func TestAMissingClaudeParserReadsEveryPaneAsBusy(t *testing.T) {
	t.Parallel()
	wired := screens(fakeAgyDialogs{}, nil)
	unwired := wired
	unwired.ClaudeParser = nil
	for _, screen := range []string{claudeSpinner, claudeIdle, codexIdle, grokIdle, ""} {
		if !unwired.PaneStillBusy(screen) {
			t.Fatalf("without a claude parser %q must read busy", screen)
		}
	}
	if !wired.PaneStillBusy(claudeSpinner) || !wired.PaneStillBusy(codexBusy) || wired.PaneStillBusy(claudeIdle) || wired.PaneStillBusy(codexIdle) {
		t.Fatal("with the parser wired the spinner is busy and the idle screens are not")
	}
	for _, c := range []struct {
		kind, screen string
		status       herdr.AgentStatus
	}{
		{"claude", claudeSpinner, herdr.StatusIdle},
		{"claude", claudeSpinner, herdr.StatusWorking},
		{"claude", claudeIdle, herdr.StatusIdle},
		{"codex", claudeSpinner, herdr.StatusIdle},
		{"codex", codexIdle, herdr.StatusIdle},
		{"grok", grokIdle, herdr.StatusIdle},
	} {
		if got := diagnoseStill(Context{RunID: "r", Kind: c.kind, KnownJobs: new(uint32)}, c.screen, c.status, unwired); got != (Finding{Working, "foreground_activity"}) {
			t.Errorf("%s %s without a claude parser: %+v", c.kind, c.status, got)
		}
		e := newEnv(t, c.kind, c.status, c.screen, "")
		e.obs.Screens = unwired
		got, err := e.observe(t, c.kind)
		if err != nil || got.Finding != (Finding{Working, "foreground_activity"}) {
			t.Errorf("%s %s observed without a claude parser: %+v %v", c.kind, c.status, got, err)
		}
	}
	e := newEnv(t, "codex", herdr.StatusIdle, claudeSpinner, "")
	got, err := e.observe(t, "codex")
	wantFinding(t, got, err, Working, "foreground_activity")
	e = newEnv(t, "claude", herdr.StatusIdle, claudeSpinner, "")
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Working, "foreground_activity")
}

func TestAgySigningInIsUnreadableNotWorking(t *testing.T) {
	signing := "Antigravity CLI\n⠋ Signing in...\n"
	first := sampleOf(signing, herdr.StatusWorking)
	last := sampleOf(signing+" ", herdr.StatusWorking)
	s := &stubScreens{}
	if got := Diagnose(Context{RunID: "r", Kind: "agy"}, first, last, signing, s); got != (Finding{Unreadable, "signing_in"}) {
		t.Fatalf("%+v", got)
	}
	if got := Diagnose(Context{RunID: "r", Kind: "claude"}, first, last, signing, s); got == (Finding{Unreadable, "signing_in"}) {
		t.Fatal("the rule is agy-only")
	}
}
