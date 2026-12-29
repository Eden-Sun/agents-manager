package delivery

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func ReadComposer(ctx context.Context, p Pane, pane string) (string, error) {
	return p.ReadStyled(ctx, pane, ScanSource, composerReadLines)
}

func notAttempted(reason string) *Delivered {
	return &Delivered{Kind: NotAttempted, Reason: reason, Retry: true}
}

func readyBudget(kind, screen string, youngClaude bool) time.Duration {
	if youngClaude || kind == "agy" && agyscreen.IsSigningIn(screen) {
		return youngRunReadyWait
	}
	return unreadableRetryWait
}

func unreadable() *Delivered { return notAttempted("composer_unreadable") }

func (s Services) ComposerReady(ctx context.Context, run db.Run, kind, screen string) *Delivered {
	refreshed := func(pending string) (string, *Delivered) {
		pane := trimmed(run.PaneID)
		if pane == "" {
			return "", notAttempted(pending)
		}
		client, err := s.Host.PaneFor(ctx, run)
		if err != nil {
			return "", notAttempted(pending)
		}
		out, err := ReadComposer(ctx, client, pane)
		if err != nil {
			return "", notAttempted(pending)
		}
		return out, nil
	}
	switch {
	case kind == "codex" && CwdPromptOpen(screen):
		if s.CwdPrompt == nil || s.Host == nil {
			return notAttempted(CodexCwdPromptReason)
		}
		if _, err := s.CwdPrompt.AnswerIfShown(ctx, run); err != nil {
			return notAttempted(CodexCwdPromptReason)
		}
		out, bad := refreshed(CodexCwdPromptReason)
		if bad != nil {
			return bad
		}
		if CwdPromptOpen(out) {
			return notAttempted(CodexCwdPromptReason)
		}
		screen = out
	case kinds.Harness(kind) == "claude":
		if _, cold := tuiprompts.ColdResumeChoice(screen); cold {
			if s.Resume == nil || s.Host == nil {
				return notAttempted(ClaudeResumePendingReason)
			}
			if err := s.Resume.AcceptIfShown(ctx, run); err != nil {
				return notAttempted(ClaudeResumePendingReason)
			}
			out, bad := refreshed(ClaudeResumePendingReason)
			if bad != nil {
				return bad
			}
			screen = out
		}
	}
	if kind == "codex" {
		if s.Notices == nil {
			return unreadable()
		}
		if ReviewOpen(screen) {
			s.Notices.ObserveHookReview(ctx, run, screen)
			return notAttempted(CodexHookReviewReason)
		}
		banner := BannerBlocksTyping(screen)
		s.Notices.ObserveBanner(ctx, run, banner)
		if banner {
			return notAttempted(CodexBannerReason)
		}
		if CodexHasQueuedFollowup(screen) {
			return notAttempted("composer_busy")
		}
	}
	if kind == "agy" {
		if s.AgyScreen == nil || s.AgyInsert == nil {
			return unreadable()
		}
		if reason, ok := s.AgyScreen.BlockingDialog(screen); ok {
			return notAttempted(reason)
		}
		if reason, ok := s.AgyInsert.Refuses(run.ID, screen); ok {
			return notAttempted(reason)
		}
	}
	switch s.recognizers().BoxState(kind, screen) {
	case composer.BoxEmpty:
		return nil
	case composer.BoxNonEmpty:
		return notAttempted("composer_busy")
	case composer.BoxUnready:
		return unreadable()
	}
	return unreadable()
}

func (s Services) PlanDelivery(ctx context.Context, p Pane, run db.Run, bot db.Bot, text string, forcePane, waitedForLog bool) (Plan, *Delivered) {
	target := trimmed(run.PaneID)
	if target == "" {
		return Plan{}, notAttempted("no_pane_to_type_into")
	}
	if s.DeadPanes == nil || s.Host == nil {
		return Plan{}, notAttempted("host_unreadable")
	}
	if s.DeadPanes.PaneTargetStale(ctx, p, run) {
		return Plan{}, &Delivered{Kind: NotAttempted, Reason: "pane_reused"}
	}
	marked := s.Host.PaneTypedMemo(run.ID)
	if !marked {
		v, err := s.Host.PaneTyped(ctx, run.ID)
		if err != nil {
			slog.Warn("could not read runs.pane_typed; assuming this pane needs typing", "run", run.ID, "error", err)
			v = true
		}
		marked = v
	}
	claude := kinds.Harness(bot.Kind) == "claude"
	guardedCodexPaste := bot.Kind == "codex" && (strings.ContainsAny(text, "$@") || strings.HasPrefix(text, "/"))
	timedSubmit := submitGap(bot.Kind) > 0
	if !(forcePane || marked || claude || guardedCodexPaste || timedSubmit || !p.AgentSessionBound(ctx, target)) &&
		!(bot.Kind == "agy" && agyOverlayShown(ctx, p, target)) {
		return Plan{Kind: PlanAgentPrompt, Target: target}, nil
	}
	hostIsLocal, err := s.Host.ProjectHostIsLocal(ctx, bot.ProjectID)
	if err != nil {
		slog.Warn("cannot read the bot's host; not typing without knowing which evidence applies", "run", run.ID, "error", err)
		return Plan{}, notAttempted("host_unreadable")
	}
	var transcriptPath *string
	if run.TranscriptPath != nil {
		if (kinds.Harness(bot.Kind) == "claude" || bot.Kind == "agy") && hostIsLocal && !s.Host.LocalTranscriptAllowed(ctx, bot, *run.TranscriptPath) {
			transcriptPath = nil
		} else {
			transcriptPath = run.TranscriptPath
		}
	}
	var paneCols *uint32
	if cols, ok, err := p.PaneSize(ctx, target); err == nil && ok {
		paneCols = &cols
	}
	var codexLog *string
	if bot.Kind == "codex" && hostIsLocal && run.NativeSessionID != nil {
		if home, ok := s.Host.CodexHome(ctx, bot); ok {
			if path, found := transcriptread.CodexSessionLog(ctx, s.Files, home, *run.NativeSessionID); found {
				codexLog = &path
			}
		}
	}
	proof, refused := ChooseProof(ctx, s.Files, ProofInputs{
		Kind:           bot.Kind,
		HostIsLocal:    hostIsLocal,
		Hooks:          bot.InjectHooks != 0,
		SessionID:      run.NativeSessionID,
		TranscriptPath: transcriptPath,
		CodexLog:       codexLog,
		WaitedForLog:   waitedForLog,
		PaneCols:       paneCols,
		FreshRun:       claude && run.ResumeSessionID == nil && run.ResumeOutcome == nil,
	}, text)
	if refused != nil {
		return Plan{}, refused
	}
	screen, err := ReadComposer(ctx, p, target)
	if err != nil {
		slog.Warn("could not read the pane before typing", "run", run.ID, "error", err)
		return Plan{}, unreadable()
	}
	if bot.Kind == "agy" {
		closed, refused := s.closeAgyOverlay(ctx, p, run, target, screen)
		if refused != nil {
			return Plan{}, refused
		}
		screen = closed
	}
	isUnreadable := func(d *Delivered) bool {
		return d != nil && d.Kind == NotAttempted && d.Reason == "composer_unreadable"
	}
	ready := s.ComposerReady(ctx, run, bot.Kind, screen)
	if isUnreadable(ready) {
		budget := readyBudget(bot.Kind, screen, claude && s.youngRun(run))
		start := s.Clock.MonoNow()
		for s.Clock.Since(start) < budget && !(claude && claudeDialogShown(screen)) {
			if s.Clock.Sleep(ctx, unreadablePoll) != nil {
				break
			}
			refreshed, err := ReadComposer(ctx, p, target)
			if err != nil {
				continue
			}
			screen = refreshed
			ready = s.ComposerReady(ctx, run, bot.Kind, screen)
			if !isUnreadable(ready) {
				break
			}
		}
	}
	if ready != nil {
		return Plan{}, ready
	}
	return Plan{Kind: PlanType, Pane: target, Proof: proof, Submit: SubmitEnter}, nil
}

func agyOverlayShown(ctx context.Context, p Pane, pane string) bool {
	screen, err := ReadComposer(ctx, p, pane)
	_, open := agyEscOverlay(screen)
	return err == nil && open
}

func (s Services) closeAgyOverlay(ctx context.Context, p Pane, run db.Run, pane, screen string) (string, *Delivered) {
	reason, open := agyEscOverlay(screen)
	if !open || s.AgyState == nil || s.AgyState.IsInserting(run.ID) {
		return screen, nil
	}
	keys, ok := p.(Typist)
	if !ok || !keys.Current(ctx) {
		return "", notAttempted(reason)
	}
	if err := keys.SendKeys(ctx, pane, []string{"esc"}); err != nil {
		slog.Warn("could not close agy's overlay before delivering", "run", run.ID, "reason", reason, "error", err)
		return "", notAttempted(reason)
	}
	if err := s.settle(ctx, TypeSettleMS); err != nil {
		return "", notAttempted(reason)
	}
	after, err := ReadComposer(ctx, p, pane)
	if err != nil {
		return "", unreadable()
	}
	if reason, open := agyEscOverlay(after); open {
		return "", notAttempted(reason)
	}
	return after, nil
}

func (s Services) youngRun(run db.Run) bool {
	started, ok := rstime.ParseRFC3339(run.StartedAt)
	return ok && s.Clock.Now().Sub(started.Instant) < youngRunAge
}

func claudeDialogShown(screen string) bool {
	if tuiprompts.StuckAtLogin(screen) || tuiprompts.IsClaudeStartupDialog(screen) || tuiprompts.IsAutoModeOffer(screen) ||
		tuiprompts.IsSwitchModelDialog(screen) || ClaudeOpenChoiceMenu(screen) {
		return true
	}
	_, rm := tuiprompts.DangerousRmPrompt(screen)
	return rm
}
