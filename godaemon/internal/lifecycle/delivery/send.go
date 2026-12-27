package delivery

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

const (
	agentPromptTimeout  = 10 * time.Second
	bracketedPasteOpen  = "\x1b[200~"
	bracketedPasteClose = "\x1b[201~"
	agyClearExtra       = 4
)

type Typist interface {
	Pane
	SendText(ctx context.Context, pane, text string) error
	SendKeys(ctx context.Context, pane string, keys []string) error
	WaitForOutput(ctx context.Context, pane, source string, lines uint32, needle string, timeout time.Duration) (bool, error)
	ViewportRows(ctx context.Context, pane string) (*uint32, error)
	Prompt(ctx context.Context, target, text string, timeout time.Duration) error
	Current(ctx context.Context) bool
}

type PaneMarker interface {
	RememberPaneTyped(runID ports.RunID)
	SetPaneTyped(ctx context.Context, runID ports.RunID) error
}

type PromptGuard interface {
	FinalAgentPromptGuard(ctx context.Context, p Typist, run db.Run, bot db.Bot, target string) (reason string, refused bool)
}

type AgyInsertState interface {
	RefuseBeforeTyping(ctx context.Context, p Typist, run db.Run, pane, screen string) (reason string, refused bool)
	IsInserting(runID ports.RunID) bool
	ScreenRefusal(runID ports.RunID, screen string) (reason string, refused bool)
}

type LatePending struct {
	Kind     string
	Pane     string
	Proof    Proof
	Offset   uint64
	Baseline int
	Text     string
	Since    string
}

type LateProof interface {
	Clear(runID ports.RunID)
	Remember(ctx context.Context, runID ports.RunID, p LatePending) error
}

type CodexHistory interface {
	Mark(ctx context.Context, bot db.Bot, run db.Run) (mark any, ok bool)
	Landed(ctx context.Context, mark any, text string) bool
}

type Ready struct {
	Kind     PlanKind
	Target   string
	Pane     string
	Proof    Proof
	Submit   Submit
	Offset   uint64
	Baseline int
	mark     any
}

type Typing struct {
	Ready bool
	Typed Ready
	Done  Delivered
}

func done(d Delivered) Typing { return Typing{Done: d} }

func refused(reason string) Typing {
	return done(Delivered{Kind: NotAttempted, Reason: reason, Retry: true})
}

func unproven(reason string) Delivered { return Delivered{Kind: Unproven, Reason: reason} }

func (s Services) settle(ctx context.Context, ms int) error {
	return s.Clock.Sleep(ctx, time.Duration(ms)*time.Millisecond)
}

func (s Services) Evidence(ctx context.Context, kind string, proof Proof, offset uint64, screen, text string) (int, error) {
	switch proof.Kind {
	case ProofEchoRow:
		lines := rustLines(screen)
		for i, l := range lines {
			lines[i] = composer.StripANSI(l)
		}
		return EchoRowHits(kind, strings.Join(lines, "\n"), text), nil
	case ProofTranscript:
		return ProofHits(ctx, s.Files, proof, offset, text)
	case ProofUnverified:
	}
	return 0, nil
}

func (s Services) boxStateTyped(kind, screen, text string) composer.BoxState {
	return s.recognizers().BoxStateWithin(kind, screen, composer.TypedTail(text))
}

func ClaudeSurveyTakesDigits(kind, text, screen string) bool {
	return kinds.Harness(kind) == "claude" && text != "" && text[0] >= '0' && text[0] <= '9' && tuiprompts.IsFeedbackSurvey(screen)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func wrapBracketedPaste(text string) []string {
	limit := herdr.SendTextChunk - len(bracketedPasteOpen) - len(bracketedPasteClose)
	chunks := herdr.SplitPaste(text, limit)
	pieces := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		pieces = append(pieces, bracketedPasteOpen+chunk+bracketedPasteClose)
	}
	return pieces
}

func SendPieces(kind, text string) []string {
	if kind == "codex" && strings.HasPrefix(text, "/") && strings.Contains(text, "\n") {
		return []string{" " + text}
	}
	if kind == "agy" && text != "" {
		if !isASCII(text) {
			if strings.HasPrefix(text, "/") && !strings.Contains(text, "\n") {
				return append([]string{"/"}, wrapBracketedPaste(text[1:])...)
			}
			return wrapBracketedPaste(text)
		}
		if strings.ContainsRune("?!@", rune(text[0])) {
			c, n := utf8.DecodeRuneInString(text)
			pieces := []string{bracketedPasteOpen + string(c) + bracketedPasteClose}
			if text[n:] != "" {
				pieces = append(pieces, text[n:])
			}
			return pieces
		}
	}
	return []string{text}
}

func sendTyped(ctx context.Context, p Typist, pane, kind, text string) error {
	for i, piece := range SendPieces(kind, text) {
		if err := p.SendText(ctx, pane, piece); err != nil {
			if i > 0 {
				return &TypedError{Err: err}
			}
			return err
		}
	}
	return nil
}

func (s Services) awaitTyped(ctx context.Context, p Typist, pane, text string) error {
	settle := TypeSettleMS * time.Millisecond
	started := s.Clock.MonoNow()
	if needle, ok := EchoNeedle(text); ok {
		hit, err := p.WaitForOutput(ctx, pane, ScanSource, uint32(composer.TypedTail(text)), needle, settle)
		if err != nil {
			slog.Debug("pane.wait_for_output unavailable; falling back to the fixed settle", "pane", pane, "error", err)
		} else if hit {
			return nil
		}
	}
	return s.Clock.Sleep(ctx, max(settle-s.Clock.Since(started), 0))
}

func CodexCompletionOpen(screen string) bool {
	rows := rustLines(composer.StripANSI(composer.CodexMainConversation(screen)))
	at, ok := composer.ComposerRowIdx("codex", rows)
	if !ok {
		return false
	}
	var menu []string
	for i := at - 1; i >= 0; i-- {
		if t := strings.TrimSpace(rows[i]); t != "" {
			menu = append(menu, t)
		}
	}
	if len(menu) > 0 {
		hint, rest := menu[0], menu[1:]
		if strings.HasPrefix(hint, "enter insert") && strings.Contains(hint, "esc close") {
			for _, row := range rest[:min(len(rest), 2)] {
				if row == "no matches" || strings.Contains(row, "[Skill]") || strings.Contains(row, "[App]") || strings.Contains(row, "[Plugin]") {
					return true
				}
			}
			return false
		}
		if strings.HasPrefix(hint, "enter/tab insert · esc close") {
			if strings.Contains(hint, "↑/↓ select") {
				return true
			}
			for _, row := range rest[:min(len(rest), 16)] {
				if row == "Mentions" || row == "no matches" {
					return true
				}
			}
			return false
		}
	}
	prefix, ok := strings.CutPrefix(rows[at], "› /")
	if !ok {
		return false
	}
	prefix = strings.TrimRightFunc(prefix, unicode.IsSpace)
	if strings.ContainsFunc(prefix, unicode.IsSpace) {
		return false
	}
	for i := at - 1; i >= 0; i-- {
		row := rows[i]
		if !strings.HasPrefix(row, "› /") && strings.HasPrefix(row, "  /") {
			continue
		}
		option, ok := strings.CutPrefix(row, "› /")
		if !ok {
			return false
		}
		command, description, ok := strings.Cut(option, "  ")
		return ok && strings.HasPrefix(command, prefix) && strings.TrimSpace(description) != ""
	}
	return false
}

func CodexDialogOpen(screen string) bool {
	screen = composer.CodexMainConversation(screen)
	return ReviewOpen(screen) || CwdPromptOpen(screen) || live.PermissionApprovalOpen(screen) ||
		live.PickerOpen(screen, tuiprompts.IsCodexModelMigrationPrompt) || BannerBlocksTyping(screen)
}

func ComposerStillHolds(kind, screen, text string) bool {
	if composer.BoxShowsOurFoldedPaste(kind, screen, text) {
		return true
	}
	shown, ok := composer.ComposerTextWholeWithin(kind, screen, composer.TypedTail(text))
	return ok && composer.RowsSpellText(shown, text)
}

func TextStillInBox(kind, screen, text string) bool {
	if composer.BoxShowsOurFoldedPaste(kind, screen, text) {
		return true
	}
	shown, ok := composer.ComposerTextWholeWithin(kind, screen, composer.TypedTail(text))
	return ok && strings.Contains(squash(shown), squash(panetext.ForPane(kind, text)))
}

func (s Services) DismissCodexCompletion(ctx context.Context, p Typist, pane, kind, screen, text string) (bool, error) {
	if kind != "codex" || !CodexCompletionOpen(screen) {
		return true, nil
	}
	if CodexDialogOpen(screen) || !ComposerStillHolds(kind, screen, text) {
		return false, nil
	}
	if err := p.SendKeys(ctx, pane, []string{"Escape"}); err != nil {
		return false, err
	}
	if err := s.settle(ctx, TypeSettleMS); err != nil {
		return false, err
	}
	after, err := ReadComposer(ctx, p, pane)
	if err != nil {
		return false, err
	}
	return CodexDraftReadyAfterEscape(after, text), nil
}

func CodexDraftReadyAfterEscape(screen, text string) bool {
	return !CodexCompletionOpen(screen) && !CodexDialogOpen(screen) && ComposerStillHolds("codex", screen, text)
}

func (s Services) submittedBoxState(kind, screen, text string) composer.BoxState {
	state := s.boxStateTyped(kind, screen, text)
	if state == composer.BoxUnready && !s.recognizers().unready(kind, screen) && composer.TallBoxHoldsTail(kind, screen, text) {
		return composer.BoxNonEmpty
	}
	return state
}

func submittedHolds(kind, screen, text string) bool {
	return ComposerStillHolds(kind, screen, text) || composer.TallBoxHoldsTail(kind, screen, text)
}

func (s Services) mayPressRetrySubmit(kind, screen, text string, positiveEvidence, pressedAgain bool) bool {
	return !pressedAgain && !positiveEvidence && s.submittedBoxState(kind, screen, text) == composer.BoxNonEmpty &&
		!panetext.InvisibleReviewNotice(screen) && submittedHolds(kind, screen, text)
}

func PressSubmit(ctx context.Context, p Typist, t Ready) error {
	return p.SendKeys(ctx, t.Pane, t.Submit.Keys())
}

func (s Services) RetrySubmitReady(ctx context.Context, p Typist, kind, text string, t Ready) (bool, error) {
	if kind != "codex" {
		return true, nil
	}
	screen, err := ReadComposer(ctx, p, t.Pane)
	if err != nil {
		return false, err
	}
	if !s.mayPressRetrySubmit(kind, screen, text, false, false) {
		return false, nil
	}
	return s.DismissCodexCompletion(ctx, p, t.Pane, kind, screen, text)
}

func (s Services) PrepareDelivery(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, plan Plan) (Ready, *Delivered) {
	if s.DeadPanes == nil {
		return Ready{}, notAttempted("host_unreadable")
	}
	if s.DeadPanes.PaneTargetStale(ctx, p, run) {
		return Ready{}, &Delivered{Kind: NotAttempted, Reason: "pane_reused"}
	}
	switch plan.Kind {
	case PlanAgentPrompt:
		return Ready{Kind: PlanAgentPrompt, Target: plan.Target}, nil
	case PlanType:
	case PlanNone:
		return Ready{}, notAttempted("no_delivery_plan")
	}
	if s.Marker == nil {
		return Ready{}, notAttempted("pane_typed_unwritable")
	}
	s.Marker.RememberPaneTyped(run.ID)
	if err := s.Marker.SetPaneTyped(ctx, run.ID); err != nil {
		slog.Warn("could not record runs.pane_typed before typing; nothing was typed", "run", run.ID, "error", err)
		return Ready{}, notAttempted("pane_typed_unwritable")
	}
	before, err := ReadComposer(ctx, p, plan.Pane)
	if err != nil {
		slog.Warn("could not read the pane before typing", "run", run.ID, "error", err)
		return Ready{}, unreadable()
	}
	if not := s.ComposerReady(ctx, run, bot.Kind, before); not != nil {
		return Ready{}, not
	}
	var offset uint64
	if plan.Proof.Kind == ProofTranscript {
		offset, err = TranscriptLen(ctx, s.Files, plan.Proof.Path)
		switch {
		case err == nil:
			plan.Proof.AbsentAtBaseline = false
		case plan.Proof.AbsentAtBaseline && errors.Is(err, fs.ErrNotExist):
			offset = 0
		default:
			slog.Warn("evidence file unreadable before typing", "run", run.ID, "path", plan.Proof.Path, "error", err)
			return Ready{}, notAttempted("transcript_unreadable")
		}
	}
	baseline, err := s.Evidence(ctx, bot.Kind, plan.Proof, offset, before, text)
	if err != nil {
		slog.Warn("could not take the evidence baseline before typing", "run", run.ID, "error", err)
		return Ready{}, notAttempted("transcript_unreadable")
	}
	ready := Ready{Kind: PlanType, Pane: plan.Pane, Proof: plan.Proof, Submit: plan.Submit, Offset: offset, Baseline: baseline}
	if s.History != nil {
		if mark, ok := s.History.Mark(ctx, bot, run); ok {
			ready.mark = mark
		}
	}
	return ready, nil
}

func (s Services) TypePrepared(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, ready Ready) (Delivered, error) {
	t, err := s.TypeText(ctx, p, run, bot, text, ready)
	if err != nil {
		return Delivered{}, err
	}
	if !t.Ready {
		return t.Done, nil
	}
	if err := PressSubmit(ctx, p, t.Typed); err != nil {
		return Delivered{}, &TypedError{Err: err}
	}
	d, err := s.ConfirmSubmitted(ctx, p, run, bot, text, t.Typed)
	if err != nil {
		return d, &TypedError{Err: err, Pressed: true}
	}
	return d, nil
}

func (s Services) ExecuteDelivery(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, plan Plan) (Delivered, error) {
	ready, not := s.PrepareDelivery(ctx, p, run, bot, text, plan)
	if not != nil {
		return *not, nil
	}
	return s.TypePrepared(ctx, p, run, bot, text, ready)
}

func (s Services) DeliverPrompt(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, forcePane, waitedForLog bool) (Delivered, error) {
	plan, not := s.PlanDelivery(ctx, p, run, bot, text, forcePane, waitedForLog)
	if not != nil {
		return *not, nil
	}
	return s.ExecuteDelivery(ctx, p, run, bot, text, plan)
}

func (s Services) agentPrompt(ctx context.Context, p Typist, run db.Run, bot db.Bot, target, text string) (Typing, error) {
	if s.Guard == nil {
		return refused("host_unreadable"), nil
	}
	if reason, no := s.Guard.FinalAgentPromptGuard(ctx, p, run, bot, target); no {
		slog.Warn("agent.prompt final pane fence refused delivery", "run", run.ID, "reason", reason)
		return refused(reason), nil
	}
	if !p.Current(ctx) {
		return refused("host_changed"), nil
	}
	if err := p.Prompt(ctx, target, text, agentPromptTimeout); err != nil {
		return Typing{}, err
	}
	return done(Delivered{Kind: Handed}), nil
}

func (s Services) dismissAgySurvey(ctx context.Context, p Typist, pane, typed string) (screen string, open bool, err error) {
	if err = p.SendKeys(ctx, pane, []string{"0"}); err != nil {
		return
	}
	if err = s.settle(ctx, TypeSettleMS); err != nil {
		return
	}
	if screen, err = ReadComposer(ctx, p, pane); err != nil || agyscreen.FeedbackSurveyOpen(screen) {
		return screen, err == nil, err
	}
	if !agyscreen.StrayZeroAfter(screen, typed) {
		return
	}
	if err = p.SendKeys(ctx, pane, []string{"backspace"}); err != nil {
		return
	}
	if err = s.settle(ctx, TypeSettleMS); err != nil {
		return
	}
	screen, err = ReadComposer(ctx, p, pane)
	return
}

func (s Services) clearAgyPaste(ctx context.Context, p Typist, pane, text string) (bool, error) {
	presses := max(len(rustLines(strings.TrimSpace(text))), 1) + agyClearExtra
	for range presses {
		screen, err := ReadComposer(ctx, p, pane)
		if err != nil {
			return false, err
		}
		plain := composer.StripANSI(screen)
		rules := 0
		for _, l := range rustLines(plain) {
			if strings.HasPrefix(strings.TrimSpace(l), "─") {
				rules++
			}
		}
		if rules < 2 {
			return false, nil
		}
		if rewind.AgyComposerOf(plain) == nil {
			return true, nil
		}
		if !AgyComposerIsOurs(screen, text) {
			return false, nil
		}
		if err := p.SendKeys(ctx, pane, []string{"ctrl+u"}); err != nil {
			return false, err
		}
		if err := s.settle(ctx, TypeSettleMS); err != nil {
			return false, err
		}
	}
	screen, err := ReadComposer(ctx, p, pane)
	if err != nil {
		return false, err
	}
	return rewind.AgyComposerOf(composer.StripANSI(screen)) == nil, nil
}

func truncatedResult(cleared bool) Typing {
	if cleared {
		return refused("paste_truncated")
	}
	return done(unproven("paste_truncated_uncleared"))
}

func (s Services) TypeText(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, ready Ready) (out Typing, failed error) {
	inBox := false
	defer func() {
		if !inBox {
			return
		}
		if failed != nil {
			failed = &TypedError{Err: failed}
		}
		out.Done.InBox = out.Done.Kind == NotAttempted
	}()
	if s.Typing != nil && !s.Typing.TypingStarts(ctx, bot.ID) {
		return refused("maintenance_window"), nil
	}
	switch ready.Kind {
	case PlanAgentPrompt:
		return s.agentPrompt(ctx, p, run, bot, ready.Target, text)
	case PlanType:
	case PlanNone:
		return refused("no_delivery_plan"), nil
	}
	pane, proof, offset, baseline := ready.Pane, ready.Proof, ready.Offset, ready.Baseline
	read := func() (string, error) { return ReadComposer(ctx, p, pane) }
	before, err := read()
	if err != nil {
		slog.Warn("could not read the pane immediately before typing", "run", run.ID, "error", err)
		return refused("composer_unreadable"), nil
	}
	agy := bot.Kind == "agy"
	if agy {
		if s.AgyState == nil {
			return refused("composer_unreadable"), nil
		}
		if reason, no := s.AgyState.RefuseBeforeTyping(ctx, p, run, pane, before); no {
			return refused(reason), nil
		}
		if s.AgyState.IsInserting(run.ID) {
			if before, err = read(); err != nil {
				return refused("composer_unreadable"), nil
			}
			if reason, no := s.AgyState.ScreenRefusal(run.ID, before); no {
				return refused(reason), nil
			}
		}
		if reason, open := agyEscOverlay(before); open {
			if err := p.SendKeys(ctx, pane, []string{"esc"}); err != nil {
				return Typing{}, err
			}
			return refused(reason), nil
		}
		if agyscreen.FeedbackSurveyOpen(before) {
			screen, open, err := s.dismissAgySurvey(ctx, p, pane, "")
			if err != nil {
				return Typing{}, err
			}
			if open {
				return refused("feedback_survey_open"), nil
			}
			before = screen
		}
	}
	if ClaudeSurveyTakesDigits(bot.Kind, text, before) {
		return refused("feedback_survey_open"), nil
	}
	if not := s.ComposerReady(ctx, run, bot.Kind, before); not != nil {
		return done(*not), nil
	}

	if err := sendTyped(ctx, p, pane, bot.Kind, text); err != nil {
		return Typing{}, err
	}
	inBox = true
	if err := s.awaitTyped(ctx, p, pane, text); err != nil {
		return Typing{}, err
	}
	seen, err := read()
	if err != nil {
		return Typing{}, err
	}
	if agy {
		if dialog, open := agyscreen.BlockingDialog(seen); open && dialog == agyscreen.Resume {
			return done(unproven("screen_changed_after_typing")), nil
		}
	}
	inserting := agy && s.AgyState.IsInserting(run.ID)
	_, overlay := agyEscOverlay(seen)
	if inserting && (overlay || agyscreen.FeedbackSurveyOpen(seen)) {
		return done(unproven("screen_changed_after_typing")), nil
	}
	if reason, open := agyEscOverlay(seen); agy && open {
		if err := p.SendKeys(ctx, pane, []string{"esc"}); err != nil {
			return Typing{}, err
		}
		if err := s.settle(ctx, TypeSettleMS); err != nil {
			return Typing{}, err
		}
		return refused(reason), nil
	}
	if agy && agyscreen.FeedbackSurveyOpen(seen) {
		screen, open, err := s.dismissAgySurvey(ctx, p, pane, text)
		if err != nil {
			return Typing{}, err
		}
		if open {
			return refused("feedback_survey_open"), nil
		}
		seen = screen
	}
	if _, cold := tuiprompts.ColdResumeChoice(seen); kinds.Harness(bot.Kind) == "claude" && cold {
		if s.Resume == nil || s.Resume.AcceptIfShown(ctx, run) != nil {
			return done(unproven(ClaudeResumePendingReason)), nil
		}
		if seen, err = read(); err != nil {
			return Typing{}, err
		}
	}
	empty := func() bool { return s.boxStateTyped(bot.Kind, seen, text) == composer.BoxEmpty }
	grew := func() (bool, error) {
		n, err := s.Evidence(ctx, bot.Kind, proof, offset, seen, text)
		return n > baseline, err
	}
	reread := func() error {
		if err := s.settle(ctx, TypeSettleMS); err != nil {
			return err
		}
		seen, err = read()
		return err
	}
	boxEmpty := empty()
	evidenceGrew, err := grew()
	if err != nil {
		return Typing{}, err
	}
	rounds := 0
	for ; rounds < LatePasteRounds && ShouldRepaste(proof, boxEmpty, evidenceGrew); rounds++ {
		if err := reread(); err != nil {
			return Typing{}, err
		}
		boxEmpty = empty()
		if evidenceGrew, err = grew(); err != nil {
			return Typing{}, err
		}
	}
	paste := func() error {
		if err := sendTyped(ctx, p, pane, bot.Kind, text); err != nil {
			return err
		}
		if err := s.awaitTyped(ctx, p, pane, text); err != nil {
			return err
		}
		if seen, err = read(); err != nil {
			return err
		}
		if empty() {
			return reread()
		}
		return nil
	}
	doubled := func() bool { return PasteDoubled(bot.Kind, seen, text, composer.TypedTail(text)) }
	if ShouldRepaste(proof, boxEmpty, evidenceGrew) {
		slog.Warn("the paste did not reach the composer; pasting once more", "run", run.ID, "bot", bot.Name, "rounds", rounds)
		if err := paste(); err != nil {
			return Typing{}, err
		}
		if !empty() && !doubled() {
			if err := reread(); err != nil {
				return Typing{}, err
			}
		}
		if doubled() {
			cleared := false
			switch {
			case inserting:
			case agy:
				if cleared, err = s.clearAgyPaste(ctx, p, pane, text+text); err != nil {
					return Typing{}, err
				}
				if cleared {
					if seen, err = read(); err != nil {
						return Typing{}, err
					}
				}
			default:
				if err := p.SendKeys(ctx, pane, []string{"ctrl+c"}); err != nil {
					return Typing{}, err
				}
				if err := reread(); err != nil {
					return Typing{}, err
				}
				cleared = empty()
			}
			if !cleared {
				return done(unproven("paste_doubled_uncleared")), nil
			}
			slog.Warn("the first paste arrived after the second; cleared the doubled text and pasting once", "run", run.ID, "bot", bot.Name)
			if err := paste(); err != nil {
				return Typing{}, err
			}
			if doubled() {
				return done(unproven("paste_doubled_uncleared")), nil
			}
		}
	} else if rounds > 1 {
		slog.Warn("the paste reached the composer late; not pasting again", "run", run.ID, "bot", bot.Name, "rounds", rounds)
	} else if proof.Kind == ProofUnverified && boxEmpty {
		for range UnverifiedSettleRnds {
			if err := reread(); err != nil {
				return Typing{}, err
			}
			if !empty() {
				break
			}
		}
	}
	state := s.boxStateTyped(bot.Kind, seen, text)
	if lost := FindLostHead(bot.Kind, seen, text, composer.TypedTail(text)); lost != nil && state == composer.BoxNonEmpty {
		rows, err := p.ViewportRows(ctx, pane)
		if err != nil {
			rows = nil
		}
		if lost.Truncated(rows) {
			switch {
			case inserting:
				return done(unproven("paste_truncated_inserting")), nil
			case agy:
				if !AgyComposerIsOurs(seen, text) {
					return done(unproven("paste_truncated_foreign")), nil
				}
				slog.Warn("the composer lost the head of the paste; clearing it with ctrl+u instead of sending half", "run", run.ID, "bot", bot.Name)
				cleared, err := s.clearAgyPaste(ctx, p, pane, text)
				if err != nil {
					return Typing{}, err
				}
				inBox = !cleared
				return truncatedResult(cleared), nil
			}
			slog.Warn("the composer lost the head of the paste; clearing it instead of sending half", "run", run.ID, "bot", bot.Name)
			if err := p.SendKeys(ctx, pane, []string{"ctrl+c"}); err != nil {
				return Typing{}, err
			}
			if err := reread(); err != nil {
				return Typing{}, err
			}
			inBox = !empty()
			return truncatedResult(!inBox), nil
		}
	}
	if bot.Kind == "muse" && state == composer.BoxNonEmpty {
		if matched, applies := composer.MuseVisibleTailMatches(seen, text); applies && !matched {
			return done(unproven("composer_unreadable")), nil
		}
	}
	switch state {
	case composer.BoxNonEmpty:
	case composer.BoxEmpty:
		if proof.Kind != ProofUnverified {
			ok, err := grew()
			if err != nil {
				return Typing{}, err
			}
			if ok {
				return done(Delivered{Kind: Submitted}), nil
			}
		}
		return done(unproven("nothing_typed")), nil
	case composer.BoxUnready:
		return done(unproven("composer_unreadable")), nil
	}
	dismissed, err := s.DismissCodexCompletion(ctx, p, pane, bot.Kind, seen, text)
	if err != nil {
		return Typing{}, err
	}
	if !dismissed {
		return done(unproven("codex_completion_unresolved")), nil
	}
	if gap := submitGap(bot.Kind); gap > 0 {
		if err := s.Clock.Sleep(ctx, gap); err != nil {
			return Typing{}, err
		}
	}
	return Typing{Ready: true, Typed: ready}, nil
}

func (s Services) sameSession(ctx context.Context, runID ports.RunID, proof Proof) SessionMatch {
	if proof.Kind != ProofTranscript {
		return SessionSame
	}
	if s.Store == nil {
		return SessionUnavailable
	}
	return SameSession(ctx, s.Store, string(runID), proof)
}

func noteCodex(kind string, source codexrollout.Evidence) {
	if kind == "codex" {
		codexrollout.Note("delivery", source)
	}
}

func (s Services) historyLanded(ctx context.Context, run db.Run, t Ready, text string) bool {
	if t.mark == nil || s.History == nil || !s.History.Landed(ctx, t.mark, text) {
		return false
	}
	slog.Info("prompt proven submitted by the codex thread history", "run", run.ID)
	codexrollout.Note("delivery", codexrollout.EvidenceStructured)
	return true
}

func (s Services) ConfirmSubmitted(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, t Ready) (Delivered, error) {
	read := func() (string, error) { return ReadComposer(ctx, p, t.Pane) }
	if held, ok := t.mark.(io.Closer); ok {
		defer held.Close()
	}
	if s.Late != nil {
		s.Late.Clear(run.ID)
	}
	submittedAt := db.Now()
	pressedAgain := false
poll:
	for range SubmitChecks {
		if err := s.settle(ctx, SubmitSettleMS); err != nil {
			return Delivered{}, err
		}
		now, err := read()
		if err != nil {
			return Delivered{}, err
		}
		if _, cold := tuiprompts.ColdResumeChoice(now); kinds.Harness(bot.Kind) == "claude" && cold {
			if s.Resume == nil || s.Resume.AcceptIfShown(ctx, run) != nil {
				return unproven(ClaudeResumePendingReason), nil
			}
			continue
		}
		switch s.sameSession(ctx, run.ID, t.Proof) {
		case SessionSame:
		case SessionChanged:
			slog.Warn("the session changed while delivering; the transcript proof no longer applies", "run", run.ID, "bot", bot.Name)
			return unproven("session_changed"), nil
		case SessionUnavailable:
			continue
		}
		state := s.submittedBoxState(bot.Kind, now, text)
		n, evErr := s.Evidence(ctx, bot.Kind, t.Proof, t.Offset, now, text)
		grew := evErr == nil && n > t.Baseline
		if !grew && s.historyLanded(ctx, run, t, text) {
			return Delivered{Kind: Submitted}, nil
		}
		if grew {
			slog.Info("prompt typed into the pane and proven submitted", "run", run.ID, "bot", bot.Name)
			source := codexrollout.EvidenceScreen
			if t.Proof.Kind == ProofTranscript {
				source = codexrollout.EvidenceRollout
			}
			noteCodex(bot.Kind, source)
			return Delivered{Kind: Submitted}, nil
		}
		switch {
		case state == composer.BoxEmpty && t.Proof.Kind == ProofUnverified:
			slog.Warn("prompt typed and submitted; no lossless evidence on this run", "run", run.ID, "bot", bot.Name)
			noteCodex(bot.Kind, codexrollout.EvidenceScreen)
			return Delivered{Kind: Unverified}, nil
		case state == composer.BoxNonEmpty && panetext.InvisibleReviewNotice(now):
			slog.Warn("claude is asking to review a prompt it cleaned of invisible characters; not pressing Enter", "run", run.ID, "bot", bot.Name)
			return unproven("invisible_chars_review"), nil
		case state == composer.BoxNonEmpty && s.mayPressRetrySubmit(bot.Kind, now, text, false, pressedAgain):
			ok, err := s.DismissCodexCompletion(ctx, p, t.Pane, bot.Kind, now, text)
			if err != nil {
				return Delivered{}, err
			}
			if !ok {
				break poll
			}
			slog.Warn("prompt still in the composer after the submit key; pressing it again", "run", run.ID, "bot", bot.Name)
			if err := p.SendKeys(ctx, t.Pane, t.Submit.Keys()); err != nil {
				return Delivered{}, err
			}
			pressedAgain = true
		}
	}
	last, err := read()
	if err != nil {
		return Delivered{}, err
	}
	state := s.submittedBoxState(bot.Kind, last, text)
	if state == composer.BoxEmpty && s.historyLanded(ctx, run, t, text) {
		return Delivered{Kind: Submitted}, nil
	}
	why := "not_proven_submitted"
	switch state {
	case composer.BoxNonEmpty:
		why = "composer_changed_or_unreadable"
		if submittedHolds(bot.Kind, last, text) {
			why = "still_in_box"
		}
	case composer.BoxUnready:
		why = "composer_unreadable"
	case composer.BoxEmpty:
	}
	if !(state == composer.BoxNonEmpty && TextStillInBox(bot.Kind, last, text)) && s.Late != nil {
		pending := LatePending{Kind: bot.Kind, Pane: t.Pane, Proof: t.Proof, Offset: t.Offset, Baseline: t.Baseline, Text: text, Since: submittedAt}
		if err := s.Late.Remember(ctx, run.ID, pending); err != nil {
			slog.Warn("could not persist late proof baseline; the in-process watcher remains active", "run", run.ID, "bot", bot.Name, "error", err)
		}
	}
	slog.Warn("could not prove the prompt was submitted", "run", run.ID, "bot", bot.Name, "reason", why)
	return unproven(why), nil
}

type Landed int

const (
	LandedUnknown Landed = iota
	LandedYes
	LandedNo
)

func (s Services) SubmitLanded(ctx context.Context, p Typist, run db.Run, bot db.Bot, text string, t Ready) (Landed, Delivered) {
	grew := func(screen string) bool {
		n, err := s.Evidence(ctx, bot.Kind, t.Proof, t.Offset, screen, text)
		return err == nil && n > t.Baseline
	}
	for range SubmitChecks {
		if s.settle(ctx, SubmitSettleMS) != nil {
			break
		}
		if t.Proof.Kind == ProofTranscript && s.sameSession(ctx, run.ID, t.Proof) == SessionSame && grew("") {
			return LandedYes, Delivered{Kind: Submitted}
		}
		now, err := ReadComposer(ctx, p, t.Pane)
		if err != nil {
			continue
		}
		switch s.boxStateTyped(bot.Kind, now, text) {
		case composer.BoxNonEmpty:
			return LandedNo, Delivered{}
		case composer.BoxEmpty:
			if t.Proof.Kind == ProofUnverified {
				return LandedYes, Delivered{Kind: Unverified}
			}
			if t.Proof.Kind == ProofEchoRow && grew(now) {
				return LandedYes, Delivered{Kind: Submitted}
			}
		case composer.BoxUnready:
		}
	}
	return LandedUnknown, Delivered{}
}

type SentProof struct {
	proof    Proof
	offset   uint64
	baseline int
	text     string
}

func SentProofOf(t Ready, text string) (SentProof, bool) {
	if t.Proof.Kind != ProofTranscript {
		return SentProof{}, false
	}
	return SentProof{proof: t.Proof, offset: t.Offset, baseline: t.Baseline, text: text}, true
}

func (s Services) Shows(ctx context.Context, sent SentProof) bool {
	n, err := LogHitsSince(ctx, s.Files, sent.proof.Format, sent.proof.Path, sent.offset, sent.text)
	return err == nil && n > sent.baseline
}

func agyEscOverlay(screen string) (string, bool) {
	if agyscreen.ShortcutsHelpOpen(screen) {
		return "shortcuts_help_open", true
	}
	if agyscreen.QuotaMenuOpen(screen) {
		return "quota_menu_open", true
	}
	return "", false
}
