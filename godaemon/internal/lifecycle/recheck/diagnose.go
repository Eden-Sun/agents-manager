package recheck

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Outcome string

const (
	Blocked    Outcome = "blocked"
	Working    Outcome = "working"
	Background Outcome = "background"
	Idle       Outcome = "idle"
	Draft      Outcome = "draft"
	Unreadable Outcome = "unreadable"
	PaneGone   Outcome = "pane_gone"
	TurnOpen   Outcome = "turn_open"
)

type Finding struct {
	Outcome Outcome
	Reason  string
}

func found(o Outcome, reason string) Finding { return Finding{Outcome: o, Reason: reason} }

type Observed struct {
	Finding        Finding
	BackgroundJobs uint32
	ScreenSummary  []string
}

func FromFinding(f Finding) Observed { return Observed{Finding: f} }

type Sample struct {
	Screen  herdr.PaneRead
	Status  *herdr.AgentStatus
	AgyLive *agybusy.LiveState
}

func (s Sample) SameAs(o Sample) bool {
	return s.Screen.Text == o.Screen.Text && s.Screen.Revision == o.Screen.Revision && s.Screen.Format == o.Screen.Format &&
		eqPtr(s.Status, o.Status) && eqPtr(s.AgyLive, o.AgyLive)
}

func eqPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

type Context struct {
	RunID      string
	Kind       string
	Turn       *string
	KnownJobs  *uint32
	Background uint32
	AgyHeld    bool
}

type Screens interface {
	AgyBlockingDialog(screen string) bool
	AgyShortcutsHelpOpen(screen string) bool
	AgyFeedbackSurveyOpen(screen string) bool
	PaneStillBusy(screen string) bool
	ExtractReply(kind, screen string) (string, bool)
	ClaudeIdleEvidence(run ports.RunID, screen string, known *uint32) observed.Evidence
	CompactingSince(run ports.RunID) bool
}

func agyForegroundWork(screen string) bool {
	return agyscreen.ForegroundBusy(screen) && agyscreen.IsBusy(screen)
}

func Diagnose(cx Context, first, last Sample, plain string, s Screens) Finding {
	kind := cx.Kind
	box := composer.BoxStateFor(kind, last.Screen.Text)
	promptView := plain
	if kind == "agy" && agyForegroundWork(plain) && agyForegroundWork(composer.StripANSI(first.Screen.Text)) {
		trimmed := strings.TrimRight(plain, " \t\r\n")
		start := strings.LastIndexByte(trimmed, '\n') + 1
		if footer, ok := strings.CutPrefix(strings.TrimSpace(trimmed[start:]), "esc to cancel"); ok {
			promptView = trimmed[:start] + footer
		}
	}
	if observed.Menu(plain) ||
		(strings.TrimSpace(plain) != "" && tuiprompts.ScreenHasAnswerablePrompt(promptView)) ||
		tuiprompts.StuckAtLogin(plain) ||
		(kind == "agy" && (s.AgyBlockingDialog(plain) || s.AgyShortcutsHelpOpen(plain) || s.AgyFeedbackSurveyOpen(plain))) {
		return found(Blocked, "answerable_prompt")
	}
	if kind == "agy" && cx.Turn == nil && agyscreen.IsSigningIn(plain) {
		return found(Unreadable, "signing_in")
	}
	if !first.SameAs(last) {
		return found(Working, "activity_changed")
	}
	var claude *observed.Evidence
	if kinds.Harness(kind) == "claude" {
		e := s.ClaudeIdleEvidence(cx.RunID, plain, cx.KnownJobs)
		claude = &e
	}
	if (kind != "agy" && s.PaneStillBusy(plain)) || s.CompactingSince(cx.RunID) || compacting.ScreenShows(plain) {
		return found(Working, "foreground_activity")
	}
	if live := last.AgyLive; live != nil {
		if live.ToolConfirmationPending || live.PendingInputCount > 0 {
			return found(Working, "pending_input")
		}
		if live.TaskCount == 0 && !live.IsFullyIdle() {
			return found(Working, "foreground_activity")
		}
	}
	if cx.Background > 0 && box != composer.BoxUnready {
		return found(Background, "background_work")
	}
	if is(claude, observed.EvidenceWorking) ||
		(kind == "agy" && (agyscreen.IsBusy(plain) || cx.AgyHeld)) ||
		(cx.Turn != nil && toolProgress(s, kind, plain)) {
		return found(Working, "foreground_activity")
	}
	switch box {
	case composer.BoxNonEmpty:
		return found(Draft, "unsent_draft")
	case composer.BoxUnready:
		return found(Unreadable, "missing_composer")
	case composer.BoxEmpty:
	}
	if cx.Turn != nil {
		return found(TurnOpen, "turn_unconfirmed")
	}
	agrees := isStatus(last.Status, herdr.StatusIdle) || (isStatus(last.Status, herdr.StatusWorking) && is(claude, observed.EvidenceIdle))
	if !agrees || is(claude, observed.EvidenceUnknown) {
		return found(Working, "status_unconfirmed")
	}
	return found(Idle, "empty_composer")
}

func is(e *observed.Evidence, want observed.Evidence) bool { return e != nil && *e == want }

func isStatus(s *herdr.AgentStatus, want herdr.AgentStatus) bool { return s != nil && *s == want }

func toolProgress(s Screens, kind, plain string) bool {
	reply, ok := s.ExtractReply(kind, plain)
	return ok && poller.IsToolProgress(reply)
}

func TailSummary(text string) []string {
	lines := composer.Lines(composer.StripANSI(text))
	var rows []string
	for i := len(lines) - 1; i >= 0 && len(rows) < 5; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		var b strings.Builder
		n := 0
		for _, c := range lines[i] {
			if unicode.IsControl(c) {
				continue
			}
			if n == 160 {
				break
			}
			b.WriteRune(c)
			n++
		}
		rows = append(rows, b.String())
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

func TargetChanged() error { return ports.NewLcConflict("recheck_target_changed", nil) }

func HostUnavailable() error {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "recheck_host_unavailable", "retryable": true}}
}
