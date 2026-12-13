package prompt

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	tabSettle         = 700 * time.Millisecond
	suggestionCridSQL = "SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND client_request_id = ?"
)

type Suggestions interface {
	Set(runID string, text *string) bool
	Forget(runID string) bool
}

type StatusEvents interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type SuggestionDeps struct {
	Store  Suggestions
	Events StatusEvents
}

type SuggestionAcceptor struct {
	s *DraftSubmitter
	d SuggestionDeps
}

func NewSuggestionAcceptor(s *DraftSubmitter, d SuggestionDeps) (*SuggestionAcceptor, error) {
	if s == nil || d.Store == nil || d.Events == nil {
		return nil, ErrMissingDeps
	}
	return &SuggestionAcceptor{s: s, d: d}, nil
}

func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func isASCII(r rune) bool { return r < 0x80 }

func sameSentence(draft, expect string) bool {
	var text strings.Builder
	var last rune = -1
	for _, part := range strings.Split(draft, "\n") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		first := []rune(part)[0]
		if last >= 0 && isASCII(last) && isASCII(first) {
			text.WriteByte(' ')
		}
		text.WriteString(part)
		r := []rune(part)
		last = r[len(r)-1]
	}
	return text.String() == strings.TrimSpace(expect)
}

func suggestionRefused(reason string, run db.Run, tabSent bool, extra map[string]any) *ports.LcError {
	body := map[string]any{"run_id": run.ID, "retryable": true, "sent": false, "tab_sent": tabSent}
	maps.Copy(body, extra)
	return ports.NewLcConflict(reason, body)
}

func annotateCleanup(err *ports.LcError, restored bool) *ports.LcError {
	switch err.Kind {
	case ports.LcConflict, ports.LcUnprocessable, ports.LcUnavailable, ports.LcUncommitted:
		out := *err
		out.Body = maps.Clone(err.Body)
		if out.Body == nil {
			out.Body = map[string]any{}
		}
		out.Body["tab_sent"] = true
		out.Body["suggestion_restored"] = restored
		return &out
	case ports.LcUpstream:
		out := *err
		out.Message = fmt.Sprintf("%s (tab_sent=true, suggestion_restored=%v)", err.Message, restored)
		return &out
	case ports.LcNotFound, ports.LcNotFoundValue, ports.LcBad, ports.LcBadValue, ports.LcForbidden:
	}
	return err
}

func withTabSent(err *ports.LcError, sent bool) *ports.LcError {
	if err.Kind == ports.LcConflict {
		err.Body["tab_sent"] = sent
	}
	return err
}

func (a *SuggestionAcceptor) emit(ctx context.Context, botID string) {
	if err := a.d.Events.BotStatusChanged(ctx, ports.BotID(botID)); err != nil {
		slog.Warn("prompt suggestion bot-status projection failed", "bot", botID, "error", err)
	}
}

func (a *SuggestionAcceptor) Accept(ctx context.Context, botID, expectText string, expectRunID *string, clientRequestID string) (ports.PromptOut, error) {
	o, s := a.s.o, a.s
	guard, err := o.d.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	defer guard.Unlock()
	detached, cancel, derr := detachAfterLock(ctx)
	if derr != nil {
		return ports.PromptOut{}, lcUp(derr)
	}
	defer cancel()
	ctx = detached
	expect := strings.TrimSpace(expectText)
	if expect == "" {
		return ports.PromptOut{}, lcBad("suggestion must not be empty")
	}
	if strings.TrimSpace(clientRequestID) == "" {
		return ports.PromptOut{}, lcBad("client_request_id must not be empty")
	}
	if err := o.d.Interrupt.SettleLocked(ctx, ports.BotID(botID), stop.EvidenceNothing); err != nil {
		slog.Warn("上一次打斷欠著的收尾還是寫不進去", "bot", botID, "error", err)
	}
	if err := o.d.Owed.SettleLocked(ctx, ports.BotID(botID)); err != nil {
		slog.Warn("欠著的送達結果還是寫不進去", "bot", botID, "error", err)
	}
	bot, err := readBot(ctx, o.d.Store, botID)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	if kinds.Harness(bot.Kind) != "claude" {
		return ports.PromptOut{}, ports.NewLcConflict("suggestion_unsupported", map[string]any{"kind": bot.Kind, "sent": false})
	}
	conv, err := db.EnsureConversationID(ctx, o.d.Store, botID)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	var existing *db.Turn
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		existing, err = turnByRequest(ctx, q, conv, clientRequestID)
		return err
	}); err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if existing != nil {
		return o.d.Prompts.AnswerForTurn(ctx, *existing)
	}
	run, err := o.SubmitGates(ctx, botID, *bot, conv)
	if err != nil {
		return ports.PromptOut{}, err
	}
	if expectRunID != nil && *expectRunID != run.ID {
		return ports.PromptOut{}, ports.NewLcConflict("run mismatch", map[string]any{"run_id": run.ID, "sent": false})
	}
	if run.AgentStatus != "idle" {
		return ports.PromptOut{}, ports.NewLcConflict("agent is busy", map[string]any{"run_id": run.ID, "agent_status": run.AgentStatus, "sent": false})
	}
	client, err := o.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		return ports.PromptOut{}, err
	}
	pane, ok := composerdraft.PaneOf(run)
	if !ok {
		return ports.PromptOut{}, NotAttemptedError(run.ID, "no_pane_to_type_into", true)
	}
	screen, err := client.ReadStyled(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
	if err != nil {
		return ports.PromptOut{}, composerdraft.Unreadable(run)
	}
	now, has := composer.PromptSuggestion("claude", screen)
	switch {
	case has && squash(now) == squash(expect):
	case has:
		if a.d.Store.Set(run.ID, &now) {
			a.emit(ctx, botID)
		}
		return ports.PromptOut{}, suggestionRefused("suggestion_changed", run, false, map[string]any{"suggestion": now})
	default:
		if a.d.Store.Forget(run.ID) {
			a.emit(ctx, botID)
		}
		var draft *string
		if composer.BoxStateFor("claude", screen) == composer.BoxNonEmpty {
			if d, ok := composer.ComposerTextWhole("claude", screen); ok {
				draft = &d
			}
		}
		return ports.PromptOut{}, withTabSent(composerdraft.Refusal("suggestion_gone", run, true, "claude", draft), false)
	}
	s.race("suggestion_before_tab", botID)
	p := s.d.Panes.DraftPane(client)
	if err := p.SendKeys(ctx, pane, []string{"tab"}); err != nil {
		slog.Warn("herdr refused the Tab key; nothing was accepted", "bot", botID, "error", err)
		return ports.PromptOut{}, lcUpstream(fmt.Sprintf("herdr refused the Tab key: %v", err))
	}
	if a.d.Store.Forget(run.ID) {
		a.emit(ctx, botID)
	}
	var taken *string
	for attempt := range 2 {
		if err := s.d.Draft.Clock.Sleep(ctx, tabSettle); err != nil {
			return ports.PromptOut{}, lcUp(err)
		}
		state, text, _, err := s.d.Draft.ReadDraft(ctx, p, pane, "claude")
		if err != nil {
			return ports.PromptOut{}, suggestionRefused("composer_unreadable", run, true, map[string]any{"detail": "Tab 已經按了，之後讀不到畫面；沒有再按任何鍵"})
		}
		switch state {
		case composer.BoxUnready:
			return ports.PromptOut{}, suggestionRefused("composer_unreadable", run, true, map[string]any{"detail": "Tab 已經按了，輸入框讀不出來；沒有再按任何鍵"})
		case composer.BoxEmpty:
			if attempt == 0 {
				continue
			}
			return ports.PromptOut{}, suggestionRefused("tab_not_accepted", run, true, map[string]any{"detail": "按了 Tab，輸入框沒有收下那一句；沒有再按任何鍵"})
		case composer.BoxNonEmpty:
			taken = text
		}
		break
	}
	if taken == nil || !sameSentence(*taken, expect) {
		var fresh *string
		if _, d, _, err := s.d.Draft.ReadDraft(ctx, p, pane, "claude"); err == nil {
			fresh = d
		}
		return ports.PromptOut{}, withTabSent(composerdraft.Refusal("draft_changed", run, true, "claude", fresh), true)
	}
	token := composerdraft.DraftToken(run.ID, pane, *taken)
	out, serr := s.SubmitLocked(ctx, botID, token, clientRequestID)
	switch {
	case serr == nil:
		return out, nil
	case serr.EnterMayHaveBeenSent:
		return ports.PromptOut{}, serr.Err
	}
	restored := false
	if !a.turnOwned(ctx, run.ID, conv, clientRequestID) {
		if err := s.d.Draft.Clear(ctx, p, run, *bot, token, false); err != nil {
			slog.Warn("accepted the suggestion with Tab but could not send it, and could not clear it either", "bot", botID, "error", err)
		} else {
			restored = true
		}
	}
	return ports.PromptOut{}, annotateCleanup(serr.Err, restored)
}

func (a *SuggestionAcceptor) turnOwned(ctx context.Context, runID, conv, clientRequestID string) bool {
	if inFlight, err := readInFlight(ctx, a.s.o.d.Store, runID); err == nil && inFlight != nil {
		return true
	}
	var n int64
	err := a.s.o.d.Store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, suggestionCridSQL, []any{conv, clientRequestID}, &n)
	})
	return err != nil || n > 0
}
