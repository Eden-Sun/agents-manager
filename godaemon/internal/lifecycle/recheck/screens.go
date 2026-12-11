package recheck

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type AgyDialogs interface {
	BlockingDialog(screen string) (string, bool)
	ShortcutsHelpOpen(screen string) bool
	FeedbackSurveyOpen(screen string) bool
}

type ClaudeEvidence interface {
	ClaudeIdleEvidence(run ports.RunID, screen *string, background *uint32) observed.Evidence
}

type DefaultScreens struct {
	ClaudeParser ports.CaptureParser
	Agy          AgyDialogs
	Claude       ClaudeEvidence
	Compacting   *compacting.Tracker
	Clock        ports.Clock
}

func (d DefaultScreens) AgyBlockingDialog(s string) bool {
	_, ok := d.Agy.BlockingDialog(s)
	return ok
}

func (d DefaultScreens) AgyShortcutsHelpOpen(s string) bool { return d.Agy.ShortcutsHelpOpen(s) }

func (d DefaultScreens) AgyFeedbackSurveyOpen(s string) bool { return d.Agy.FeedbackSurveyOpen(s) }

func (d DefaultScreens) PaneStillBusy(s string) bool {
	return d.ClaudeParser == nil || poller.PaneStillBusy(d.ClaudeParser, s)
}

func (d DefaultScreens) ExtractReply(kind, s string) (string, bool) {
	reply, ok, err := screen.ExtractReply(kind, s, d.ClaudeParser)
	return reply, ok && err == nil
}

func (d DefaultScreens) ClaudeIdleEvidence(run ports.RunID, s string, known *uint32) observed.Evidence {
	return d.Claude.ClaudeIdleEvidence(run, &s, known)
}

func (d DefaultScreens) CompactingSince(run ports.RunID) bool {
	_, ok := d.Compacting.SinceAt(run, d.Clock.Now())
	return ok
}
