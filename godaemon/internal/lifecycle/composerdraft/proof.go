package composerdraft

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func (s Service) DraftProof(ctx context.Context, p Pane, run db.Run, bot db.Bot, pane, draft string) (delivery.Proof, error) {
	local, err := s.Host.ProjectHostIsLocal(ctx, bot.ProjectID)
	if err != nil {
		return delivery.Proof{}, notAttempted(run.ID, "host_unreadable", true)
	}
	transcript := run.TranscriptPath
	if transcript != nil && kinds.Harness(bot.Kind) == "claude" && local && !s.Host.LocalTranscriptAllowed(ctx, bot, *transcript) {
		transcript = nil
	}
	var codexLog *string
	if bot.Kind == "codex" && local && run.NativeSessionID != nil {
		if home, ok := s.Host.CodexHome(ctx, bot); ok {
			if path, found := transcriptread.CodexSessionLog(ctx, s.Files, home, *run.NativeSessionID); found {
				codexLog = &path
			}
		}
	}
	var cols *uint32
	if c, ok, err := p.PaneSize(ctx, pane); err == nil && ok {
		cols = &c
	}
	in := delivery.ProofInputs{
		Kind: bot.Kind, HostIsLocal: local, Hooks: bot.InjectHooks != 0, SessionID: run.NativeSessionID,
		TranscriptPath: transcript, CodexLog: codexLog, PaneCols: cols,
	}
	proof, not := delivery.ChooseProof(ctx, s.Files, in, draft)
	if not != nil {
		return delivery.Proof{}, notAttempted(run.ID, not.Reason, not.Retry)
	}
	if proof.Kind == delivery.ProofTranscript {
		return proof, nil
	}
	return delivery.Proof{Kind: delivery.ProofUnverified}, nil
}

func squashed(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)
}

func ownEntry(entries []string, draft string) (string, bool) {
	want := squashed(draft)
	if want == "" {
		return "", false
	}
	for _, e := range entries {
		if squashed(e) == want {
			return e, true
		}
	}
	return "", false
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if strings.HasSuffix(s, "\n") {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func (s Service) newUserEntries(ctx context.Context, format delivery.LogFormat, path string, offset uint64) ([]string, error) {
	buf, err := transcriptread.ReadSince(ctx, s.Files, path, int64(offset), "session log")
	if err != nil {
		return nil, err
	}
	body := strings.ToValidUTF8(string(buf), "�")
	var out []string
	for _, line := range rustLines(body) {
		if t, ok := delivery.LogUserText(format, line); ok {
			out = append(out, pastedcontent.Original(t))
		}
	}
	return out, nil
}

func (s Service) readText(ctx context.Context, p Pane, pane string) (string, error) {
	r, err := p.ReadSnapshot(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
	return r.Text, err
}

func (s Service) Confirm(ctx context.Context, p Pane, run db.Run, bot db.Bot, pane string, proof delivery.Proof, offset uint64, draft string) (delivery.Delivered, *string, error) {
	pressedAgain := false
	for range delivery.SubmitChecks {
		s.sleep(ctx, delivery.SubmitSettleMS)
		screen, err := s.readText(ctx, p, pane)
		if err != nil {
			return delivery.Delivered{}, nil, err
		}
		switch delivery.SameSession(ctx, s.Store, run.ID, proof) {
		case delivery.SessionChanged:
			return delivery.Delivered{Kind: delivery.Unproven, Reason: "session_changed"}, nil, nil
		case delivery.SessionUnavailable:
			continue
		case delivery.SessionSame:
		}
		state := s.Recognizers.BoxState(bot.Kind, screen)
		switch {
		case state == composer.BoxEmpty && proof.Kind == delivery.ProofTranscript:
			got, err := s.newUserEntries(ctx, proof.Format, proof.Path, offset)
			if err != nil {
				return delivery.Delivered{}, nil, err
			}
			if len(got) == 0 {
				continue
			}
			slog.Info("submitted the draft in the composer; the session log shows it", "run", run.ID, "bot", bot.Name)
			exact := draft
			if len(got) == 1 {
				exact = got[0]
			} else if own, ok := ownEntry(got, draft); ok {
				exact = own
			}
			if strings.TrimSpace(exact) == "" {
				return delivery.Delivered{Kind: delivery.Submitted}, nil, nil
			}
			return delivery.Delivered{Kind: delivery.Submitted}, &exact, nil
		case state == composer.BoxEmpty:
			slog.Warn("submitted the draft in the composer; no lossless evidence on this run", "run", run.ID, "bot", bot.Name)
			return delivery.Delivered{Kind: delivery.Unverified}, nil, nil
		case state == composer.BoxNonEmpty && !pressedAgain:
			if now, ok := composer.ComposerTextWhole(bot.Kind, screen); ok && now == draft {
				slog.Warn("the draft is still in the composer after Enter; pressing it again", "run", run.ID, "bot", bot.Name)
				if err := p.SendKeys(ctx, pane, delivery.SubmitEnter.Keys()); err != nil {
					return delivery.Delivered{}, nil, err
				}
				pressedAgain = true
			}
		}
	}
	screen, err := s.readText(ctx, p, pane)
	if err != nil {
		return delivery.Delivered{}, nil, err
	}
	var why string
	switch s.Recognizers.BoxState(bot.Kind, screen) {
	case composer.BoxNonEmpty:
		why = "still_in_box"
	case composer.BoxUnready:
		why = "composer_unreadable"
	case composer.BoxEmpty:
		why = "not_proven_submitted"
	}
	return delivery.Delivered{Kind: delivery.Unproven, Reason: why}, nil, nil
}

func ensureOne(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New(what)
	}
	return nil
}

func (s Service) RecordExactText(ctx context.Context, turnID, msgID, text string) error {
	return s.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE messages SET content = ? WHERE id = ?", text, msgID)
		if err != nil {
			return err
		}
		if err := ensureOne(res, "composer submission message disappeared before text correction"); err != nil {
			return err
		}
		res, err = q.ExecContext(ctx, "UPDATE turns SET prompt_text = ?, composer_draft_proof = NULL WHERE id = ?", text, turnID)
		if err != nil {
			return err
		}
		return ensureOne(res, "composer submission turn disappeared before text correction")
	})
}

func (s Service) ClearProofCheckpoint(ctx context.Context, turnID string) error {
	return s.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE turns SET composer_draft_proof = NULL WHERE id = ?", turnID)
		if err != nil {
			return err
		}
		return ensureOne(res, "composer submission turn disappeared before clearing its proof")
	})
}

type proofCheckpoint struct {
	Format    string `json:"format"`
	Path      string `json:"path"`
	SessionID string `json:"session_id"`
	Offset    uint64 `json:"offset"`
}

func ProofCheckpoint(proof delivery.Proof, offset uint64) *string {
	if proof.Kind != delivery.ProofTranscript {
		return nil
	}
	var format string
	switch proof.Format {
	case delivery.LogClaude:
		format = "claude"
	case delivery.LogCodex:
		format = "codex"
	case delivery.LogAgy:
		format = "agy"
	}
	raw, err := serdejson.MarshalSortedString(proofCheckpoint{Format: format, Path: proof.Path, SessionID: proof.SessionID, Offset: offset})
	if err != nil {
		return nil
	}
	return &raw
}

func (s Service) RetryExactText(ctx context.Context, turn db.Turn) error {
	var raw *string
	if err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT composer_draft_proof FROM turns WHERE id=?", turn.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		return rows.Scan(db.StrictDests(&raw)...)
	}); err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	var cp proofCheckpoint
	if err := serdejson.UnmarshalString(*raw, &cp); err != nil {
		return err
	}
	if turn.RunID == nil {
		return errors.New("composer proof has no run")
	}
	var run *db.Run
	var bot *db.Bot
	if err := s.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, *turn.RunID); err != nil || run == nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil {
		return err
	}
	if run == nil {
		return errors.New("composer proof run is gone")
	}
	if run.NativeSessionID == nil || *run.NativeSessionID != cp.SessionID {
		return errors.New("composer proof session changed")
	}
	if bot == nil {
		return errors.New("composer proof bot is gone")
	}
	local, err := s.Host.ProjectHostIsLocal(ctx, bot.ProjectID)
	if err != nil {
		return err
	}
	if !local {
		return errors.New("composer proof belongs to a remote host")
	}
	var format delivery.LogFormat
	switch {
	case kinds.Harness(bot.Kind) == "claude" && cp.Format == "claude", bot.Kind == "agy" && cp.Format == "agy":
		if !s.Host.LocalTranscriptAllowed(ctx, *bot, cp.Path) {
			return errors.New("composer transcript path is no longer trusted")
		}
		format = delivery.LogClaude
		if bot.Kind == "agy" {
			format = delivery.LogAgy
		}
	case bot.Kind == "codex" && cp.Format == "codex":
		home, ok := s.Host.CodexHome(ctx, *bot)
		if !ok {
			return errors.New("codex home is unavailable")
		}
		current, found := transcriptread.CodexSessionLog(ctx, s.Files, home, cp.SessionID)
		if !found {
			return errors.New("codex session log is unavailable")
		}
		if current != cp.Path {
			return errors.New("codex session log changed")
		}
		format = delivery.LogCodex
	default:
		return errors.New("composer proof format does not match its bot kind")
	}
	entries, err := s.newUserEntries(ctx, format, cp.Path, cp.Offset)
	if err != nil {
		return err
	}
	draft := ""
	if turn.PromptText != nil {
		draft = *turn.PromptText
	}
	var text string
	switch len(entries) {
	case 0:
		return errors.New("composer proof has no new user message yet")
	case 1:
		text = entries[0]
	default:
		text = draft
		if own, ok := ownEntry(entries, draft); ok {
			text = own
		}
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("composer proof does not contain a non-blank new user message")
	}
	var msgID *string
	if err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at, rowid LIMIT 1", turn.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			msgID = &id
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	if msgID == nil {
		return errors.New("composer submission message is gone")
	}
	return s.RecordExactText(ctx, turn.ID, *msgID, text)
}

func PendingCorrection(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("composer prompt text correction is still pending; retry with the same client_request_id: %v", err)}
}
