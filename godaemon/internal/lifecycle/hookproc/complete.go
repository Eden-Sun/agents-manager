package hookproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	carriedUserText   = "agm_user_text"
	carriedOriginKind = "agm_origin_kind"
	carriedOriginAt   = "agm_origin_at"
	transcriptTail    = 512 * 1024
	millisLayout      = "2006-01-02T15:04:05.000Z"
)

func (p *Processor) beforeTurnComplete(ctx context.Context, e *event) {
	bot, reply := ports.BotID(e.bot.ID), e.kind.Assistant
	if e.provider == "claude" && e.run != nil {
		p.Host.BackgroundStop(ctx, *e.run, e.body.Payload)
	}
	if e.admitted != nil && reply != nil {
		if err := turnclose.LoginAfterReply(ctx, p.TurnClose, e.provider, bot, *reply, e.fence); err != nil {
			slog.Warn("could not update the login state after a reply", "bot", e.bot.Name, "error", err)
		}
	}
	if e.provider == "codex" {
		if e.run != nil {
			p.Host.ScheduleCodexNoticeCapture(bot, ports.RunID(e.run.ID))
		}
		if reply != nil {
			if err := turnclose.ClearCodexLimitAfterReply(ctx, p.TurnClose, e.provider, bot, *reply); err != nil {
				slog.Warn("could not clear the codex limit after a reply", "bot", e.bot.Name, "error", err)
			}
		}
	}
	if (e.provider == "grok" || e.provider == "claude") && e.admitted != nil && reply != nil && e.run != nil {
		if at, ok := p.limitClearedByReplyAt(ctx, e, *reply); ok {
			p.Host.ClearLimitHitOlderThan(ctx, e.bot, at)
		}
	}
}

func (p *Processor) limitClearedByReplyAt(ctx context.Context, e *event, reply string) (time.Time, bool) {
	none := time.Time{}
	claude := kinds.Harness(e.bot.Kind) == "claude"
	if !(claude || e.bot.Kind == "grok") || strings.TrimSpace(reply) == "" || hookrecv.GrokReplyIsFailure(reply) {
		return none, false
	}
	host, err := p.botHost(ctx, e.bot.ID)
	if err != nil {
		return none, false
	}
	now := p.Clock.Now()
	var fired time.Time
	switch {
	case host == "local":
		at := parseTime(e.body.ReceivedAt)
		if at == nil {
			return none, false
		}
		fired = *at
	case claude && e.body.ReceivedAt != nil:
		fired = now
	default:
		return none, false
	}
	if fired.After(now.Add(5 * time.Second)) {
		return none, false
	}
	turn, err := p.inFlight(ctx, e.run.ID)
	if err != nil || turn == nil {
		return none, false
	}
	delivered := parseTime(turn.DeliveredAt)
	if delivered == nil || turn.Delivery != "ok" || turn.Origin == "external" || delivered.After(fired) {
		return none, false
	}
	return *delivered, true
}

func trimmedText(s *string) *string {
	if s == nil {
		return nil
	}
	if t := strings.TrimSpace(*s); t != "" {
		return &t
	}
	return nil
}

func (p *Processor) lastTranscriptUserText(ctx context.Context, path string) *string {
	tail, ok := transcriptread.ReadTail(ctx, p.Files, path, transcriptTail)
	if !ok {
		return nil
	}
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if text, ok := transcriptread.UserText(strings.TrimSuffix(lines[i], "\r")); ok {
			original := pastedcontent.Original(text)
			return &original
		}
	}
	return nil
}

func (p *Processor) hookUserText(ctx context.Context, fromHook *string, payload any, path *string) *string {
	if u := trimmedText(fromHook); u != nil {
		return u
	}
	if u := nonEmpty(payload, carriedUserText); u != nil {
		original := pastedcontent.Original(*u)
		return &original
	}
	if path == nil {
		return nil
	}
	return p.lastTranscriptUserText(ctx, *path)
}

type startedPrompt struct {
	text string
	at   *string
}

func (p *Processor) humanStartedPrompt(ctx context.Context, payload any, path *string) *startedPrompt {
	if kind, ok := str(payload, carriedOriginKind); ok {
		if kind != "human" {
			return nil
		}
		var at *string
		if s, ok := str(payload, carriedOriginAt); ok {
			at = &s
		}
		if text := p.hookUserText(ctx, nil, payload, nil); text != nil {
			return &startedPrompt{*text, at}
		}
		return nil
	}
	if path == nil {
		return nil
	}
	origin, ok := transcriptread.StarterOriginAt(ctx, p.Files, *path)
	if !ok || origin.Kind != "human" {
		return nil
	}
	if text := p.lastTranscriptUserText(ctx, *path); text != nil {
		return &startedPrompt{*text, origin.Timestamp}
	}
	return nil
}

func lastOtherUserMessage(ctx context.Context, q db.CoreConn, conv, turn string) (content string, status, done *string, err error) {
	rows, err := q.QueryContext(ctx, "SELECT m.content, t.status, t.completed_at FROM messages m LEFT JOIN turns t ON t.id = m.turn_id\n"+
		"          WHERE m.conversation_id = ? AND m.role = 'user' AND (m.turn_id IS NULL OR m.turn_id <> ?)\n"+
		"          ORDER BY m.created_at DESC, m.rowid DESC LIMIT 1", conv, turn)
	if err != nil {
		return "", nil, nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", nil, nil, rows.Err()
	}
	var s, d sql.NullString
	if err := rows.Scan(db.StrictDests(&content, &s, &d)...); err != nil {
		return "", nil, nil, err
	}
	return content, nullable(s), nullable(d), rows.Err()
}

func repeatsAnsweredPrompt(ctx context.Context, q db.CoreConn, conv, turn, incoming string) (bool, error) {
	content, status, _, err := lastOtherUserMessage(ctx, q, conv, turn)
	return status != nil && hookrecv.AnsweredStatus(*status) && hookrecv.PromptTextsMatch(content, incoming), err
}

func (p *Processor) storeResentPromptTx(ctx context.Context, q db.CoreConn, e *event, turn db.Turn, prompt startedPrompt) (*db.Message, error) {
	if turn.Origin != "external" || strings.TrimSpace(prompt.text) == "" {
		return nil, nil
	}
	have, _, err := scalar[int64](ctx, q, "SELECT COUNT(*) FROM messages WHERE turn_id = ? AND role = 'user'", turn.ID)
	if err != nil || have > 0 {
		return nil, err
	}
	if scheduled, err := turnclose.HasScheduledNote(ctx, q, turn.ID); err != nil || scheduled {
		return nil, err
	}
	p.race("resent_prompt_after_count_read", turn.ID)
	content, status, done, err := lastOtherUserMessage(ctx, q, e.conv, turn.ID)
	if err != nil {
		return nil, err
	}
	if status != nil && hookrecv.AnsweredStatus(*status) && hookrecv.IsStaleResend(content, done, prompt.text, prompt.at) {
		return nil, nil
	}
	m, err := turnclose.InsertUserEcho(ctx, q, p.Relays, e.run, e.conv, turn.ID, prompt.text, "hook")
	if err != nil {
		return nil, err
	}
	if m.ID == "" {
		return nil, nil
	}
	return &m, nil
}

func (p *Processor) storeResentPrompt(ctx context.Context, e *event, turn db.Turn, path *string) error {
	if turn.Origin != "external" {
		return nil
	}
	prompt := p.humanStartedPrompt(ctx, e.body.Payload, path)
	if prompt == nil {
		return nil
	}
	var added *db.Message
	if err := p.write(ctx, func(q db.CoreConn) (err error) {
		added, err = p.storeResentPromptTx(ctx, q, e, turn, *prompt)
		return err
	}); err != nil {
		return err
	}
	if added != nil {
		p.Host.EmitMessageAdded(ctx, ports.BotID(e.bot.ID), *added)
	}
	return nil
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func upgradeClippedUserMessage(ctx context.Context, q db.CoreConn, turn, full string) (*db.Message, error) {
	want := squash(full)
	rows, err := q.QueryContext(ctx, "SELECT id, content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY id", turn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	clipped := ""
	for rows.Next() {
		var id, content string
		if err := rows.Scan(db.StrictDests(&id, &content)...); err != nil {
			return nil, err
		}
		have := squash(content)
		if clipped == "" && have != "" && len(have) < len(want) && strings.HasPrefix(want, have) {
			clipped = id
		}
	}
	if err := rows.Err(); err != nil || clipped == "" {
		return nil, err
	}
	rows.Close()
	if _, err := q.ExecContext(ctx, "UPDATE messages SET content = ?, source = 'hook', updated_at = ? WHERE id = ?", full, db.Now(), clipped); err != nil {
		return nil, err
	}
	return db.Fetch[db.Message](ctx, q, clipped)
}

type lateKeys struct {
	session, turn, event *string
}

func stampSourceEvent(ctx context.Context, q db.CoreConn, turn string, event *string) error {
	if event == nil {
		return nil
	}
	_, err := q.ExecContext(ctx, "UPDATE turns SET source_event_id = ? WHERE id = ? AND source_event_id IS NULL", *event, turn)
	return err
}

func (k lateKeys) stamp(ctx context.Context, q db.CoreConn, turn string) error {
	if _, err := q.ExecContext(ctx, "UPDATE turns SET native_session_id=COALESCE(native_session_id, ?),\n"+
		"                          native_turn_id=COALESCE(native_turn_id, ?),\n"+
		"                          delivery_verified=CASE WHEN COALESCE(native_turn_id, ?) IS NOT NULL THEN 1 ELSE delivery_verified END\n"+
		"          WHERE id=? AND status IN ('completed_fallback','completed')", k.session, k.turn, k.turn, turn); err != nil {
		return err
	}
	return stampSourceEvent(ctx, q, turn, k.event)
}

type announce struct {
	bot     string
	message *db.Message
	turn    bool
}

func owner(ctx context.Context, q db.CoreConn, conv string) (string, error) {
	bot, found, err := scalar[string](ctx, q, "SELECT bot_id FROM conversations WHERE id = ?", conv)
	if err == nil && !found {
		err = fmt.Errorf("conversation %s has no owner", conv)
	}
	return bot, err
}

func closeFallback(ctx context.Context, q db.CoreConn, turn string, why string, keys lateKeys) (bool, error) {
	outcome, err := turnctl.SetStatusOn(ctx, q, turn, "completed_fallback", "completed", why)
	if err != nil || outcome.Kind != turnctl.Applied {
		return false, err
	}
	return true, keys.stamp(ctx, q, turn)
}

func (p *Processor) fillOrDropLateHook(ctx context.Context, turn db.Turn, text string, keys lateKeys, sameTurn bool) error {
	var out announce
	if err := p.write(ctx, func(q db.CoreConn) (err error) {
		out, err = p.fillOrDropTx(ctx, q, turn, text, keys, sameTurn)
		return err
	}); err != nil {
		return err
	}
	if out.message != nil {
		p.Host.EmitMessageAdded(ctx, ports.BotID(out.bot), *out.message)
	}
	if out.turn {
		p.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	}
	return nil
}

func (p *Processor) fillOrDropTx(ctx context.Context, q db.CoreConn, turn db.Turn, text string, keys lateKeys, sameTurn bool) (announce, error) {
	replies, _, err := scalar[int64](ctx, q, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant'", turn.ID)
	if err != nil {
		return announce{}, err
	}
	p.race("late_hook_after_reply_count", turn.ID)
	empty := strings.TrimSpace(text) == ""
	if !empty && replies > 0 && sameTurn {
		return replaceFallbackTx(ctx, q, turn, text, keys)
	}
	if empty || replies > 0 {
		if sameTurn {
			return announce{}, keys.stamp(ctx, q, turn.ID)
		}
		return announce{}, nil
	}
	bot, err := owner(ctx, q, turn.ConversationID)
	if err != nil {
		return announce{}, err
	}
	if closed, err := closeFallback(ctx, q, turn.ID, "遲到的 hook 補上回覆", keys); err != nil || !closed {
		return announce{}, err
	}
	m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &turn.ID, Role: "assistant", Content: text, Source: "hook"})
	return announce{bot, &m, true}, err
}

func replaceFallbackTx(ctx context.Context, q db.CoreConn, turn db.Turn, text string, keys lateKeys) (announce, error) {
	sources, err := q.QueryContext(ctx, "SELECT id, source FROM messages WHERE turn_id=? AND role='assistant' ORDER BY created_at DESC, rowid DESC", turn.ID)
	if err != nil {
		return announce{}, err
	}
	defer sources.Close()
	latest, latestSource, onlyFallback := "", "", true
	for sources.Next() {
		var id, source string
		if err := sources.Scan(db.StrictDests(&id, &source)...); err != nil {
			return announce{}, err
		}
		if latest == "" {
			latest, latestSource = id, source
		}
		onlyFallback = onlyFallback && source == "terminal_fallback"
	}
	if err := sources.Err(); err != nil {
		return announce{}, err
	}
	sources.Close()
	agy, _, err := scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM conversations c JOIN bots b ON b.id = c.bot_id WHERE c.id = ? AND b.kind = 'agy')", turn.ConversationID)
	if err != nil {
		return announce{}, err
	}
	if agy && latest != "" && latestSource != "terminal_fallback" {
		if closed, err := closeFallback(ctx, q, turn.ID, "遲到的 hook 補上最後一段回覆", keys); err != nil || !closed {
			return announce{}, err
		}
		added, err := appendReplyTx(ctx, q, turn, text, keys.event)
		if err != nil {
			return announce{}, err
		}
		bot, err := owner(ctx, q, turn.ConversationID)
		return announce{bot, added, true}, err
	}
	if latest == "" || !agy && !onlyFallback {
		return announce{}, keys.stamp(ctx, q, turn.ID)
	}
	if closed, err := closeFallback(ctx, q, turn.ID, "遲到的 hook 以原文取代備援回覆", keys); err != nil || !closed {
		return announce{}, err
	}
	if _, err := q.ExecContext(ctx, "UPDATE messages SET content=?, source='hook', incomplete=0, updated_at=? WHERE id=?", text, db.Now(), latest); err != nil {
		return announce{}, err
	}
	bot, err := owner(ctx, q, turn.ConversationID)
	if err != nil {
		return announce{}, err
	}
	m, err := db.Fetch[db.Message](ctx, q, latest)
	return announce{bot, m, true}, err
}

func (p *Processor) recentFallbackTurn(ctx context.Context, run string, stopPrompt *string) (out *db.Turn, err error) {
	cutoff := p.Clock.Now().Add(-120 * time.Second).UTC().Format(millisLayout)
	err = p.read(func(q db.CoreConn) error {
		ids, err := column(ctx, q, "SELECT id FROM turns WHERE run_id=? AND status='completed_fallback' AND native_turn_id IS NULL\n"+
			"         AND completed_at > ? ORDER BY created_at DESC, rowid DESC", run, cutoff)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if stopPrompt != nil {
				theirs, err := submitPromptID(ctx, q, id)
				if err != nil {
					return err
				}
				if theirs != "" && theirs != *stopPrompt {
					continue
				}
			}
			out, err = db.Fetch[db.Turn](ctx, q, id)
			return err
		}
		return nil
	})
	return out, err
}

func (p *Processor) firedWithin(ctx context.Context, turn db.Turn, received *string) (bool, error) {
	if received == nil {
		return false, nil
	}
	fired, ok1 := rstime.ParseRFC3339(*received)
	started, ok2 := rstime.ParseRFC3339(turn.CreatedAt)
	if !ok1 || !ok2 || fired.Instant.Unix() < started.Instant.Unix() {
		return false, nil
	}
	var between int64
	err := p.read(func(q db.CoreConn) (err error) {
		between, _, err = scalar[int64](ctx, q, "SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND id <> ?\n"+
			"            AND (created_at > ? OR (created_at = ? AND rowid > (SELECT rowid FROM turns WHERE id = ?)))\n"+
			"            AND created_at <= ?", turn.ConversationID, turn.ID, turn.CreatedAt, turn.CreatedAt, turn.ID,
			fired.Instant.UTC().Format(millisLayout))
		return err
	})
	return between == 0, err
}

func (p *Processor) withSupplements(ctx context.Context, turn string, prompt *string) (texts []string, err error) {
	if trimmedText(prompt) == nil {
		return nil, nil
	}
	err = p.read(func(q db.CoreConn) error {
		more, err := supplements(ctx, q, turn)
		texts = append([]string{*prompt}, more...)
		return err
	})
	return texts, err
}

func (p *Processor) logCodexToolBlocks(ctx context.Context, e *event, session, turn string, stopPath *string) {
	run := *e.run
	matches := func(path string) bool {
		name := filepath.Base(path)
		return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, "-"+session+".jsonl")
	}
	path := ""
	switch {
	case stopPath != nil && matches(*stopPath):
		path = *stopPath
	case run.TranscriptPath != nil && matches(*run.TranscriptPath) && p.Host.LocalTranscriptAllowed(ctx, e.bot, *run.TranscriptPath):
		path = *run.TranscriptPath
	default:
		home, ok := p.Host.LocalCodexHome(ctx, e.bot)
		if !ok {
			return
		}
		found, ok := transcriptread.CodexSessionLog(ctx, p.Files, home, session)
		if !ok || !p.Host.LocalTranscriptAllowed(ctx, e.bot, found) {
			return
		}
		path = found
	}
	if tail, ok := transcriptread.ReadTail(ctx, p.Files, path, transcriptTail); ok {
		hookrecv.LogToolBlocks(tail, turn, "bot", e.bot.ID, "run", run.ID, "session", session)
	}
}

func (p *Processor) reannounceTurn(ctx context.Context, bot ports.BotID, turn string) {
	var found []db.Message
	if err := p.read(func(q db.CoreConn) error {
		ids, err := column(ctx, q, "SELECT id FROM messages WHERE turn_id = ? AND source = 'hook' ORDER BY created_at, rowid", turn)
		if err != nil {
			return err
		}
		for _, id := range ids {
			m, err := db.Fetch[db.Message](ctx, q, id)
			if err != nil {
				return err
			}
			if m != nil {
				found = append(found, *m)
			}
		}
		return nil
	}); err != nil {
		slog.Warn("could not re-announce hook messages of a replayed event", "turn", turn, "error", err)
		found = nil
	}
	for _, m := range found {
		p.Host.EmitMessageAdded(ctx, bot, m)
	}
	p.Host.EmitTurn(ctx, ports.TurnID(turn))
}

func (p *Processor) acceptCodexEmptyStop(ctx context.Context, e *event, turn string, eventID *string) (string, error) {
	if err := p.write(ctx, func(q db.CoreConn) error { return stampSourceEvent(ctx, q, turn, eventID) }); err != nil {
		return "", err
	}
	p.Host.ArmProgress(ctx, ports.RunID(e.run.ID), ports.BotID(e.bot.ID), ports.TurnID(turn))
	return turn, nil
}

type completion struct {
	e       *event
	eventID *string
	path    *string
	user    *string
	text    string
}

func (c completion) lateKeys() lateKeys {
	return lateKeys{c.e.kind.SessionID, c.e.kind.TurnID, c.eventID}
}

func (p *Processor) fillAndResend(ctx context.Context, c completion, turn db.Turn, sameTurn bool) (string, error) {
	if err := p.fillOrDropLateHook(ctx, turn, c.text, c.lateKeys(), sameTurn); err != nil {
		return "", err
	}
	if err := p.storeResentPrompt(ctx, c.e, turn, c.path); err != nil {
		return "", err
	}
	return turn.ID, nil
}

func (p *Processor) turnComplete(ctx context.Context, e *event, eventID *string) (string, error) {
	k, bot := e.kind, ports.BotID(e.bot.ID)
	transcript := p.vettedTranscript(ctx, e.bot, k.TranscriptPath)
	var path *string
	if transcript != nil && p.Host.LocalTranscriptAllowed(ctx, e.bot, *transcript) {
		path = transcript
		defer p.markScheduledEcho(ctx, e)
	}
	if err := p.recordCompletionOnRun(ctx, e, transcript); err != nil {
		return "", err
	}
	if eventID != nil {
		var turn string
		var found bool
		if err := p.read(func(q db.CoreConn) (err error) {
			turn, found, err = scalar[string](ctx, q, "SELECT id FROM turns WHERE source_event_id = ?", *eventID)
			return err
		}); err != nil {
			return "", err
		}
		if found {
			p.reannounceTurn(ctx, bot, turn)
			return turn, nil
		}
	}
	text := deref(k.Assistant)
	if older := e.agyOlder; older != nil {
		if older.Status == "completed_fallback" {
			return older.ID, p.fillOrDropLateHook(ctx, *older, text, lateKeys{session: k.SessionID, event: eventID}, true)
		}
		return older.ID, p.appendReply(ctx, bot, *older, text, eventID)
	}
	c := completion{e: e, eventID: eventID, path: path, user: k.User, text: text}
	dup, err := p.seenTurn(ctx, e.bot.ID, k.SessionID, k.TurnID)
	if err != nil {
		return "", err
	}
	if dup != "" {
		if e.provider == "muse" {
			return p.completeRepeatedMuseStop(ctx, c, dup)
		}
		if e.bot.Kind == "codex" && text == "" && e.admitted != nil && e.run != nil {
			current, err := p.inFlight(ctx, e.run.ID)
			if err != nil {
				return "", err
			}
			if current != nil && current.ID == dup {
				return p.acceptCodexEmptyStop(ctx, e, dup, eventID)
			}
		}
		slog.Info("duplicate hook ignored", "turn", dup)
		return "", nil
	}
	if e.provider == "codex" && e.admitted != nil && e.run != nil && k.SessionID != nil && k.TurnID != nil {
		p.logCodexToolBlocks(ctx, e, *k.SessionID, *k.TurnID, path)
	}

	var target *db.Turn
	if e.run != nil {
		if target, err = p.inFlight(ctx, e.run.ID); err != nil {
			return "", err
		}
	}
	if k.MessagesOmitted && c.text == "" {
		if target != nil && e.admitted != nil && k.TurnID != nil && (target.NativeTurnID == nil || *target.NativeTurnID == *k.TurnID) {
			slog.Info("codex notify omitted its messages; leaving the turn to the rollout", "turn", target.ID, "bot", e.bot.ID)
			return p.acceptCodexEmptyStop(ctx, e, target.ID, eventID)
		}
		slog.Warn("codex notify omitted its messages and no in-flight turn is provably its own; nothing recorded", "bot", e.bot.ID, "native_turn", deref(k.TurnID))
		return "", nil
	}
	var tooEarly bool
	if e.provider == "muse" && target != nil {
		tooEarly, err = p.museStopPredatesDelivery(ctx, e, target)
		if err != nil {
			return "", err
		}
	}

	switch {
	case target != nil && target.Delivery == "unknown":
		seen, err := p.completionUserTexts(ctx, c)
		if err != nil {
			return "", err
		}
		sent, err := p.withSupplements(ctx, target.ID, target.PromptText)
		if err != nil {
			return "", err
		}
		if noneMatch(sent, seen) {
			target = nil
			if c.user == nil {
				c.user = &seen[0]
			}
		}
	case target != nil:
		late, err := p.recentFallbackTurn(ctx, e.run.ID, k.TurnID)
		if err != nil {
			return "", err
		}
		if late == nil {
			break
		}
		seen, err := p.completionUserTexts(ctx, c)
		if err != nil {
			return "", err
		}
		ours, err := p.withSupplements(ctx, target.ID, target.PromptText)
		if err != nil {
			return "", err
		}
		theirs, err := p.sentTexts(ctx, *late)
		if err != nil {
			return "", err
		}
		if len(seen) != 0 && theirs != nil && (tooEarly || noneMatch(ours, seen) || e.provider == "muse" && ours == nil) && !noneMatch(theirs, seen) {
			return late.ID, p.fillOrDropLateHook(ctx, *late, c.text, c.lateKeys(), true)
		}
	}

	if tooEarly && target != nil {
		slog.Info("muse Stop predates delivery; leaving the turn in flight", "turn", target.ID, "bot", e.bot.ID)
		return "", nil
	}

	if e.bot.Kind == "codex" && c.text == "" && target != nil && e.run != nil && k.TurnID != nil &&
		target.NativeTurnID != nil && *target.NativeTurnID == *k.TurnID && e.admitted != nil {
		return p.acceptCodexEmptyStop(ctx, e, target.ID, eventID)
	}
	if target != nil && e.admitted != nil {
		return p.completeInFlight(ctx, c, *target)
	}
	if e.run != nil {
		late, err := p.recentFallbackTurn(ctx, e.run.ID, k.TurnID)
		if err != nil {
			return "", err
		}
		if late != nil {
			seen, err := p.completionUserTexts(ctx, c)
			if err != nil {
				return "", err
			}
			prompt, err := p.sentTexts(ctx, *late)
			if err != nil {
				return "", err
			}
			if noneMatch(prompt, seen) {
				if c.user == nil {
					c.user = &seen[0]
				}
			} else {
				same := len(seen) != 0
				if !same {
					if same, err = p.firedWithin(ctx, *late, e.body.ReceivedAt); err != nil {
						return "", err
					}
				}
				return p.fillAndResend(ctx, c, *late, same)
			}
		}
	}
	return p.insertCompletedExternal(ctx, c)
}

func (p *Processor) recordCompletionOnRun(ctx context.Context, e *event, transcript *string) error {
	if e.run == nil {
		return nil
	}
	run, k := *e.run, e.kind
	if e.provider == "codex" || e.provider == "grok" {
		if err := p.consumeResumeSession(ctx, e.bot, run, k.SessionID); err != nil {
			return err
		}
	}
	if e.provider == "agy" && !statusline.HasStatusline(run.StatusJSON) {
		model := run.RuntimeModel
		if model == nil {
			model = e.bot.Model
		}
		if status, ok := statusline.StatusJSON(model, asInt64(e.body.Payload, "lastInputTokens"), p.Host.AgyContextWindow(ctx)); ok &&
			(run.StatusJSON == nil || *run.StatusJSON != status) {
			if _, err := p.exec(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", status, run.ID); err != nil {
				return err
			}
			p.emitStatus(ctx, e.bot.ID)
		}
	}
	_, err := p.exec(ctx, "UPDATE runs SET native_session_id = COALESCE(native_session_id, ?),\n"+
		"                     transcript_path = COALESCE(?, transcript_path) WHERE id = ?", k.SessionID, transcript, run.ID)
	return err
}

func asInt64(payload any, key string) *int64 {
	v, _ := member(payload, key)
	n, ok := v.(json.Number)
	if !ok {
		return nil
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return nil
	}
	return &i
}

func (p *Processor) completeInFlight(ctx context.Context, c completion, turn db.Turn) (string, error) {
	e, bot := c.e, ports.BotID(c.e.bot.ID)
	user := trimmedText(c.user)
	var resent *startedPrompt
	if turn.Origin == "external" && user == nil {
		resent = p.humanStartedPrompt(ctx, e.body.Payload, c.path)
	}
	native, err := p.nativeEvidence(ctx, e.bot.ID, e.kind.SessionID, e.kind.TurnID)
	if err != nil {
		return "", err
	}
	var added []db.Message
	var racedFallback bool
	p.race("hook_before_complete_cas", turn.ID)
	err = p.write(ctx, func(q db.CoreConn) error {
		claimed, err := turnctl.CompleteWithNativeEvidence(ctx, q, turn.ID, *e.admitted, native)
		if err != nil {
			return err
		}
		switch claimed.Kind {
		case turnctl.Fenced:
			slog.Warn("hook 收尾：回合不屬於放行的那一代，不動", "turn", turn.ID)
			return errRollback
		case turnctl.Raced:
			if claimed.Now == "completed_fallback" {
				racedFallback = true
				return nil
			}
			if err := stampSourceEvent(ctx, q, turn.ID, c.eventID); err != nil {
				return err
			}
		case turnctl.Applied:
			if err := stampSourceEvent(ctx, q, turn.ID, c.eventID); err != nil {
				return err
			}
		case turnctl.Missing, turnctl.NotRun:
		}
		if racedFallback {
			return nil
		}
		if turn.Origin == "external" {
			scheduled, err := turnclose.HasScheduledNote(ctx, q, turn.ID)
			if err != nil {
				return err
			}
			if user != nil && !scheduled {
				have, err := column(ctx, q, "SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at", turn.ID)
				if err != nil {
					return err
				}
				fresh := hookrecv.HookUserIsNew(have, *user)
				if fresh {
					repeats, err := repeatsAnsweredPrompt(ctx, q, e.conv, turn.ID, *user)
					if err != nil {
						return err
					}
					fresh = !repeats
				}
				if fresh {
					m, err := turnclose.InsertUserEcho(ctx, q, p.Relays, e.run, e.conv, turn.ID, *user, "hook")
					if err != nil {
						return err
					}
					if m.ID != "" {
						added = append(added, m)
					}
				} else {
					m, err := upgradeClippedUserMessage(ctx, q, turn.ID, *user)
					if err != nil {
						return err
					}
					if m != nil {
						added = append(added, *m)
					}
				}
			} else if resent != nil {
				m, err := p.storeResentPromptTx(ctx, q, e, turn, *resent)
				if err != nil {
					return err
				}
				if m != nil {
					added = append(added, *m)
				}
			}
		}
		if c.text == "" {
			return nil
		}
		if e.provider == "agy" {
			if repeats, err := alreadyLast(ctx, q, turn.ID, c.text); err != nil || repeats {
				return err
			}
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: e.conv, TurnID: &turn.ID, Role: "assistant", Content: c.text, Source: "hook"})
		added = append(added, m)
		return err
	})
	switch {
	case errors.Is(err, errRollback):
		return "", nil
	case err != nil:
		return "", err
	case racedFallback:
		return p.fillAndResend(ctx, c, turn, true)
	}
	for _, m := range added {
		p.Host.EmitMessageAdded(ctx, bot, m)
	}
	p.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	return turn.ID, nil
}

func (p *Processor) insertCompletedExternal(ctx context.Context, c completion) (string, error) {
	e, bot := c.e, ports.BotID(c.e.bot.ID)
	id := db.NewULID()
	native, err := p.nativeEvidence(ctx, e.bot.ID, e.kind.SessionID, e.kind.TurnID)
	if err != nil {
		return "", err
	}
	var run *string
	if e.run != nil {
		run = &e.run.ID
	}
	var added []db.Message
	if err := p.write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, native_session_id, native_turn_id, created_at, completed_at, source_event_id)\n"+
			"                 VALUES (?,?,?,'external','completed','ok',?,?,?,?,?)",
			id, e.conv, run, native.SessionID, native.TurnID, db.Now(), db.Now(), c.eventID); err != nil {
			return err
		}
		if c.user != nil && *c.user != "" {
			m, err := turnclose.InsertUserEcho(ctx, q, p.Relays, e.run, e.conv, id, *c.user, "hook")
			if err != nil {
				return err
			}
			if m.ID != "" {
				added = append(added, m)
			}
		}
		if c.text == "" {
			return nil
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: e.conv, TurnID: &id, Role: "assistant", Content: c.text, Source: "hook"})
		added = append(added, m)
		return err
	}); err != nil {
		return "", err
	}
	for _, m := range added {
		p.Host.EmitMessageAdded(ctx, bot, m)
	}
	p.Host.EmitTurn(ctx, ports.TurnID(id))
	return id, nil
}
