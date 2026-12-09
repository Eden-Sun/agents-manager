package live

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const (
	ReasonPaneReadFailed     Reason = "pane_read_failed"
	ReasonPickerOpen         Reason = "picker_open"
	ReasonComposerNotEmpty   Reason = "composer_not_empty"
	ReasonPickerFailed       Reason = "picker_failed"
	ReasonFastToggleFailed   Reason = "fast_toggle_failed"
	ReasonNoStatusLine       Reason = "no_status_line"
	ReasonHookReviewPending  Reason = "codex_hook_review_pending"
	ReasonOneshotSendFailed  Reason = "oneshot_send_failed"
	ReasonResumeSendFailed   Reason = "resume_send_failed"
	ReasonResumeNotSubmitted Reason = "resume_not_submitted"

	pickerEscapes = 4
)

type Snapshot struct {
	Text   string
	Format string
}

type Screens interface {
	Read(ctx context.Context, pane string) (string, error)
	ReadStyled(ctx context.Context, pane string) (Snapshot, error)
	SendText(ctx context.Context, pane, text string) error
	SendKey(ctx context.Context, pane, key string) error
}

type Pace struct {
	PickerEscape time.Duration
	ModelLoad    time.Duration
	ModelSettle  time.Duration
	Press        time.Duration
	FastLoad     time.Duration
	FastSettle   time.Duration
	FastCheck    time.Duration
	Readback     time.Duration
	OneshotSend  time.Duration
	OneshotWait  time.Duration
	OneshotPoll  time.Duration
	InterruptGap time.Duration
	ResumeSend   time.Duration
	ResumeWait   time.Duration
}

func DefaultPace() Pace {
	return Pace{
		PickerEscape: 400 * time.Millisecond,
		ModelLoad:    600 * time.Millisecond,
		ModelSettle:  1200 * time.Millisecond,
		Press:        700 * time.Millisecond,
		FastLoad:     600 * time.Millisecond,
		FastSettle:   1000 * time.Millisecond,
		FastCheck:    900 * time.Millisecond,
		Readback:     900 * time.Millisecond,
		OneshotSend:  600 * time.Millisecond,
		OneshotWait:  3 * time.Second,
		OneshotPoll:  250 * time.Millisecond,
		InterruptGap: 400 * time.Millisecond,
		ResumeSend:   600 * time.Millisecond,
		ResumeWait:   900 * time.Millisecond,
	}
}

type Applier struct {
	Screens         Screens
	Pace            Pace
	MigrationPrompt func(string) bool
	HookReviewOpen  func(string) bool
	Busy            func(string) bool
	InterruptReads  int
}

func (a *Applier) busy(screen string) bool {
	return a.Busy == nil || a.Busy(screen)
}

func openBy(fn func(string) bool, screen string) bool {
	return fn == nil || fn(screen)
}

func (a *Applier) read(ctx context.Context, pane string) (string, error) {
	return a.Screens.Read(ctx, pane)
}

func (a *Applier) styled(ctx context.Context, pane string) (Snapshot, error) {
	return a.Screens.ReadStyled(ctx, pane)
}

func (a *Applier) text(ctx context.Context, pane, t string) bool {
	return a.Screens.SendText(ctx, pane, t) == nil
}

func (a *Applier) key(ctx context.Context, pane, k string) bool {
	return a.Screens.SendKey(ctx, pane, k) == nil
}

func (a *Applier) pause(ctx context.Context, d time.Duration) error {
	if !sleepCtx(ctx, d) {
		return ctx.Err()
	}
	return nil
}

func (a *Applier) pickerOpen(screen string) bool {
	return PickerOpen(screen, a.MigrationPrompt)
}

func (a *Applier) closePickerChecked(ctx context.Context, pane string) (bool, error) {
	for range pickerEscapes {
		screen, err := a.read(ctx, pane)
		if err != nil {
			return false, err
		}
		if openBy(a.MigrationPrompt, screen) || RateLimitSwitchPromptOpen(screen) || SafetyRecoursePickerOpen(screen) || codexupdate.UpdateMenuOpen(screen) || openBy(a.HookReviewOpen, screen) {
			return false, nil
		}
		if !a.pickerOpen(screen) && !TranscriptBrowserOpen(screen) {
			return true, nil
		}
		if !a.key(ctx, pane, "Escape") {
			return false, nil
		}
		if err := a.pause(ctx, a.Pace.PickerEscape); err != nil {
			return false, err
		}
	}
	last, err := a.read(ctx, pane)
	if err != nil {
		return false, err
	}
	return !a.pickerOpen(last) && !TranscriptBrowserOpen(last), nil
}

func (a *Applier) ClosePicker(ctx context.Context, pane string) bool {
	ok, err := a.closePickerChecked(ctx, pane)
	return err == nil && ok
}

func (a *Applier) pressNumber(ctx context.Context, pane string, n int, needle string) (bool, error) {
	screen, err := a.read(ctx, pane)
	if err != nil {
		return false, err
	}
	if !PickerChoiceMatches(screen, needle, n, a.MigrationPrompt) {
		_, _ = a.closePickerChecked(ctx, pane)
		return false, nil
	}
	if !a.text(ctx, pane, strconv.Itoa(n)) {
		_, _ = a.closePickerChecked(ctx, pane)
		return false, nil
	}
	if err := a.pause(ctx, a.Pace.Press); err != nil {
		return false, err
	}
	return true, nil
}

func (a *Applier) applyModelAndEffort(ctx context.Context, pane, model, effort string) (bool, error) {
	fail := func() (bool, error) {
		_, _ = a.closePickerChecked(ctx, pane)
		return false, nil
	}
	if !a.text(ctx, pane, "/model") {
		return fail()
	}
	if err := a.pause(ctx, a.Pace.ModelLoad); err != nil {
		return false, err
	}
	if !a.key(ctx, pane, "Enter") {
		return fail()
	}
	if err := a.pause(ctx, a.Pace.ModelSettle); err != nil {
		return false, err
	}
	screen, err := a.read(ctx, pane)
	if err != nil {
		return false, err
	}
	if !strings.Contains(screen, "Select Model") {
		return fail()
	}
	needle := "(current)"
	if model != "" {
		needle = model
	}
	n, ok := PickerNumber(screen, needle)
	if !ok {
		return fail()
	}
	if pressed, err := a.pressNumber(ctx, pane, n, needle); err != nil || !pressed {
		return false, err
	}
	screen, err = a.read(ctx, pane)
	if err != nil {
		return false, err
	}
	if !strings.Contains(screen, "Select Reasoning Level") {
		return fail()
	}
	want := effort
	needle = "(default)"
	if want != "" {
		needle = EffortMenuLabel(want)
	}
	if needle == "" {
		return fail()
	}
	if _, found := PickerNumber(screen, needle); !found && IsNestedEffort(want) {
		more, ok := PickerNumber(screen, "More reasoning…")
		if !ok {
			return fail()
		}
		if pressed, err := a.pressNumber(ctx, pane, more, "More reasoning…"); err != nil || !pressed {
			return false, err
		}
		screen, err = a.read(ctx, pane)
		if err != nil {
			return false, err
		}
	}
	n, ok = PickerNumber(screen, needle)
	if !ok {
		return fail()
	}
	if pressed, err := a.pressNumber(ctx, pane, n, needle); err != nil || !pressed {
		return false, err
	}
	return a.closePickerChecked(ctx, pane)
}

func (a *Applier) toggleFast(ctx context.Context, pane string) bool {
	if !a.text(ctx, pane, "/fast") {
		return false
	}
	if a.pause(ctx, a.Pace.FastLoad) != nil {
		return false
	}
	if !a.key(ctx, pane, "Enter") {
		return false
	}
	return a.pause(ctx, a.Pace.FastSettle) == nil
}

func (a *Applier) reachFast(ctx context.Context, pane string, want bool, wasFast *bool) error {
	screen, err := a.read(ctx, pane)
	if err != nil {
		return ReasonPaneReadFailed
	}
	now := wasFast
	if rt, ok := ParseStatusLine(screen); ok {
		f := rt.Fast
		now = &f
	}
	known := now != nil
	var nowVal bool
	if known {
		nowVal = *now
	}
	switch PlanFast(known, nowVal, want) {
	case FastKeep:
	case FastToggle:
		if !a.toggleFast(ctx, pane) {
			return ReasonFastToggleFailed
		}
	case FastToggleThenCheck:
		if !a.toggleFast(ctx, pane) {
			return ReasonFastToggleFailed
		}
		if err := a.pause(ctx, a.Pace.FastCheck); err != nil {
			return ReasonFastToggleFailed
		}
		screen, err := a.read(ctx, pane)
		if err != nil {
			return ReasonPaneReadFailed
		}
		seenKnown, seen := false, false
		if rt, ok := ParseStatusLine(screen); ok {
			seenKnown, seen = true, rt.Fast
		}
		if NeedsSecondToggle(seenKnown, seen, want) && !a.toggleFast(ctx, pane) {
			return ReasonFastToggleFailed
		}
	}
	return nil
}

func (a *Applier) readback(ctx context.Context, pane string, bot Settings, fields []string) (CodexRuntime, error) {
	if err := a.pause(ctx, a.Pace.Readback); err != nil {
		return CodexRuntime{}, err
	}
	screen, err := a.read(ctx, pane)
	if err != nil {
		return CodexRuntime{}, ReasonPaneReadFailed
	}
	seen, ok := ParseStatusLine(screen)
	if !ok {
		return CodexRuntime{}, ReasonNoStatusLine
	}
	if err := Verify(seen, bot, fields); err != nil {
		return CodexRuntime{}, err
	}
	return seen, nil
}

func (a *Applier) composerEmpty(ctx context.Context, pane string) (empty, known bool) {
	snap, err := a.styled(ctx, pane)
	if err != nil || snap.Format != "ansi" {
		return false, false
	}
	return composer.BoxStateFor("codex", snap.Text) == composer.BoxEmpty, true
}

func (a *Applier) oneshotFail(ctx context.Context, pane string, bot Settings, why Reason) error {
	if empty, known := a.composerEmpty(ctx, pane); known && !empty {
		slog.Warn("codex oneshot /model failed and the composer is not empty; leaving it alone", "pane", pane, "why", string(why))
		return ReasonOneshotResidue
	}
	return why
}

func unstyledScreen(styled string) string {
	lines := strings.Split(styled, "\n")
	for i, l := range lines {
		lines[i] = stripANSIText(l)
	}
	return strings.Join(lines, "\n")
}

func (a *Applier) applyOneshot(ctx context.Context, pane string, bot Settings, fields []string, line, wantEffort string) (CodexRuntime, error) {
	before, err := a.read(ctx, pane)
	if err != nil {
		return CodexRuntime{}, ReasonPaneReadFailed
	}
	beforeRT, beforeOK := ParseStatusLine(before)
	beforeReplies := modelResponses(before)
	alreadyThere := beforeOK && Verify(beforeRT, bot, fields) == nil && (wantEffort == "" || beforeRT.Effort == wantEffort)
	if !a.text(ctx, pane, line) {
		return CodexRuntime{}, a.oneshotFail(ctx, pane, bot, ReasonOneshotSendFailed)
	}
	if err := a.pause(ctx, a.Pace.OneshotSend); err != nil {
		return CodexRuntime{}, err
	}
	if !a.key(ctx, pane, "Enter") {
		return CodexRuntime{}, a.oneshotFail(ctx, pane, bot, ReasonOneshotSendFailed)
	}

	deadline := time.Now().Add(a.Pace.OneshotWait)
	for {
		if err := a.pause(ctx, a.Pace.OneshotPoll); err != nil {
			return CodexRuntime{}, err
		}
		screen, rerr := a.read(ctx, pane)
		if rerr == nil {
			if kind, ok := newModelResponse(beforeReplies, modelResponses(screen)); ok {
				if kind == ModelRejected {
					slog.Warn("codex oneshot /model rejected by the TUI; not retrying through the menus", "pane", pane, "command", line)
					return CodexRuntime{}, ReasonOneshotRejected
				}
				break
			}
			if a.busy(screen) {
				return CodexRuntime{}, ReasonOneshotBecamePrompt
			}
		}
		if !time.Now().Before(deadline) {
			if rerr != nil {
				return CodexRuntime{}, a.oneshotFail(ctx, pane, bot, ReasonPaneReadFailed)
			}
			now, ok := ParseStatusLine(screen)
			switch {
			case ok && beforeOK && now == beforeRT && !HasNewNonblankLine(before, screen) && !alreadyThere:
				return CodexRuntime{}, ReasonOneshotNotSupported
			case ok && (!beforeOK || now != beforeRT):
			default:
				return CodexRuntime{}, a.oneshotFail(ctx, pane, bot, ReasonOneshotUnverified)
			}
			break
		}
	}

	deadline = time.Now().Add(a.Pace.OneshotWait)
	last := ReasonOneshotUnverified
	for {
		if screen, err := a.read(ctx, pane); err == nil {
			if seen, ok := ParseStatusLine(screen); ok {
				switch verr := Verify(seen, bot, fields); {
				case verr == nil && wantEffort != "" && seen.Effort != wantEffort:
					last = ReasonReadbackEffort
				case verr == nil:
					return seen, nil
				default:
					last, _ = verr.(Reason)
				}
			}
		}
		if !time.Now().Before(deadline) {
			return CodexRuntime{}, a.oneshotFail(ctx, pane, bot, last)
		}
		if err := a.pause(ctx, a.Pace.OneshotPoll); err != nil {
			return CodexRuntime{}, err
		}
	}
}

func (a *Applier) Apply(ctx context.Context, pane string, bot Settings, wasFast *bool, fields []string, runningVersion, modelDefaultEffort string) (CodexRuntime, error) {
	if screen, err := a.read(ctx, pane); err == nil && openBy(a.HookReviewOpen, screen) {
		return CodexRuntime{}, ReasonHookReviewPending
	}
	ok, err := a.closePickerChecked(ctx, pane)
	if err != nil {
		return CodexRuntime{}, ReasonPaneReadFailed
	}
	if !ok {
		return CodexRuntime{}, ReasonPickerOpen
	}
	if snap, err := a.styled(ctx, pane); err == nil && snap.Format == "ansi" && composer.BoxStateFor("codex", snap.Text) == composer.BoxNonEmpty {
		return CodexRuntime{}, ReasonComposerNotEmpty
	}
	if OneshotSupported(runningVersion) && hasAnyField(fields, "model", "effort", "fast") {
		line, wantEffort, cerr := OneshotModelCommand(bot, fields, modelDefaultEffort)
		switch {
		case cerr == nil:
			rt, aerr := a.applyOneshot(ctx, pane, bot, fields, line, wantEffort)
			if aerr != ReasonOneshotNotSupported {
				return rt, aerr
			}
			empty, known := a.composerEmpty(ctx, pane)
			switch {
			case known && empty:
			case known:
				slog.Warn("codex oneshot got no answer and the composer is not empty; not falling back to the menus", "pane", pane, "running_version", runningVersion)
				return CodexRuntime{}, ReasonOneshotResidue
			default:
				slog.Warn("codex oneshot got no answer and the composer cannot be read; not falling back to the menus", "pane", pane, "running_version", runningVersion)
				return CodexRuntime{}, ReasonOneshotUnverified
			}
			slog.Warn("codex oneshot /model got no answer; falling back to the menus once", "pane", pane, "running_version", runningVersion)
		case errors.Is(cerr, ReasonOneshotNoDefault):
		default:
			return CodexRuntime{}, cerr
		}
	}
	if hasAnyField(fields, "model", "effort") {
		model := strings.TrimSpace(bot.Model)
		ok, err := a.applyModelAndEffort(ctx, pane, model, ConfiguredEffort(bot))
		if err != nil {
			return CodexRuntime{}, ReasonPaneReadFailed
		}
		if !ok {
			return CodexRuntime{}, ReasonPickerFailed
		}
	}
	if hasAnyField(fields, "fast") {
		if err := a.reachFast(ctx, pane, bot.Fast, wasFast); err != nil {
			return CodexRuntime{}, err
		}
	}
	return a.readback(ctx, pane, bot, fields)
}

func (a *Applier) ApplyFastDuringTurn(ctx context.Context, pane string, bot Settings, wasFast *bool) (CodexRuntime, error) {
	plain, err := a.read(ctx, pane)
	if err != nil {
		return CodexRuntime{}, ReasonPaneReadFailed
	}
	styled, err := a.styled(ctx, pane)
	if err != nil {
		return CodexRuntime{}, ReasonPaneReadFailed
	}
	if BusyFastBlocked(plain, styled.Text, a.MigrationPrompt) {
		return CodexRuntime{}, ReasonBusyNotReady
	}
	if err := a.reachFast(ctx, pane, bot.Fast, wasFast); err != nil {
		return CodexRuntime{}, err
	}
	return a.readback(ctx, pane, bot, []string{"fast"})
}

func (a *Applier) InterruptForApply(ctx context.Context, pane string) error {
	styled, err := a.styled(ctx, pane)
	if err != nil {
		return ReasonPaneReadFailed
	}
	plain := unstyledScreen(styled.Text)
	if !a.busy(plain) || BusyFastBlocked(plain, styled.Text, a.MigrationPrompt) {
		return ReasonBusyNotReady
	}
	if !a.key(ctx, pane, "Escape") {
		return ReasonBusyNotReady
	}
	reads := a.InterruptReads
	if reads <= 0 {
		reads = 10
	}
	var prev *string
	for range reads {
		if err := a.pause(ctx, a.Pace.InterruptGap); err != nil {
			return ReasonBusyNotReady
		}
		snap, err := a.styled(ctx, pane)
		if err != nil {
			prev = nil
			continue
		}
		plain := unstyledScreen(snap.Text)
		ready := !a.busy(plain) && !a.pickerOpen(plain) && composer.BoxStateFor("codex", snap.Text) == composer.BoxEmpty
		if ready && prev != nil && *prev == plain {
			return nil
		}
		if ready {
			prev = &plain
		} else {
			prev = nil
		}
	}
	slog.Warn("codex: Esc sent for a live apply but the pane never settled back to an empty composer", "pane", pane)
	return ReasonBusyNotReady
}

func (a *Applier) SendResume(ctx context.Context, pane string) error {
	snap, err := a.styled(ctx, pane)
	if err != nil {
		return ReasonPaneReadFailed
	}
	if a.pickerOpen(unstyledScreen(snap.Text)) {
		return ReasonPickerOpen
	}
	if snap.Format == "ansi" && composer.BoxStateFor("codex", snap.Text) == composer.BoxNonEmpty {
		return ReasonComposerNotEmpty
	}
	if !a.text(ctx, pane, ResumeText) {
		return ReasonResumeSendFailed
	}
	if err := a.pause(ctx, a.Pace.ResumeSend); err != nil {
		return ReasonResumeSendFailed
	}
	for press := range 2 {
		if !a.key(ctx, pane, "Enter") {
			return ReasonResumeSendFailed
		}
		if err := a.pause(ctx, a.Pace.ResumeWait); err != nil {
			return ReasonResumeSendFailed
		}
		after, err := a.styled(ctx, pane)
		if err != nil {
			return nil
		}
		stillTyped := after.Format == "ansi" && !a.busy(unstyledScreen(after.Text)) && composer.BoxStateFor("codex", after.Text) == composer.BoxNonEmpty
		if !stillTyped {
			return nil
		}
		if press == 1 {
			return ReasonResumeNotSubmitted
		}
	}
	return nil
}

const ResumeText = "continue"

func hasAnyField(fields []string, names ...string) bool {
	for _, f := range fields {
		for _, n := range names {
			if f == n {
				return true
			}
		}
	}
	return false
}

type HerdrScreens struct {
	C *herdr.Client
}

func (h HerdrScreens) Read(_ context.Context, pane string) (string, error) {
	r, err := h.C.PaneRead(pane, "visible", 60)
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

func (h HerdrScreens) ReadStyled(_ context.Context, pane string) (Snapshot, error) {
	r, err := h.C.PaneReadANSI(pane, "visible", 60)
	if err == nil {
		return Snapshot{Text: r.Text, Format: r.Format}, nil
	}
	if !composer.AnsiUnsupported(err) {
		return Snapshot{}, err
	}
	plain, err := h.C.PaneRead(pane, "visible", 60)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Text: plain.Text, Format: "plain"}, nil
}

func (h HerdrScreens) SendText(_ context.Context, pane, text string) error {
	return h.C.PaneSendText(pane, text)
}

func (h HerdrScreens) SendKey(_ context.Context, pane, key string) error {
	return h.C.PaneSendKeys(pane, []string{key})
}
