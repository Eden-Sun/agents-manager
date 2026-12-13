package poller

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	AgyHookQuiet = 180 * time.Second

	sqlAgyHookRecent        = "SELECT MAX(received_at) FROM hook_events WHERE bot_id = ? AND provider = 'agy'"
	sqlLastAssistantMessage = "SELECT id, content, source, incomplete, turn_id FROM messages WHERE conversation_id = ? AND role = 'assistant' ORDER BY created_at DESC, rowid DESC LIMIT 1"
	sqlRememberPaneCursor   = "UPDATE runs SET last_read_revision=?, last_read_tail_hash=? WHERE id=?"
)

type AgyNativeKind int

const (
	AgyUnknown AgyNativeKind = iota
	AgyReply
	AgyOngoing
)

type AgyNative struct {
	Kind  AgyNativeKind
	Reply string
}

func squashAll(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func within(at string, now time.Time, quiet time.Duration) bool {
	t, ok := rstime.ParseRFC3339(at)
	return ok && rstime.Time{Instant: now}.Compare(t.Add(quiet)) < 0
}

func AgyNativeFromTranscript(jsonl string, sent []string, now time.Time) AgyNative {
	turns := transcript.ParseAgyTurns(jsonl)
	if len(turns) == 0 {
		return AgyNative{}
	}
	last := turns[len(turns)-1]
	prompt := squashAll(last.Prompt)
	ours := len(sent) == 0 || slices.ContainsFunc(sent, func(s string) bool {
		s = squashAll(s)
		return s != "" && (prompt == s || strings.Contains(prompt, s) || strings.Contains(s, prompt))
	})
	if !ours {
		return AgyNative{}
	}
	if last.Closed {
		if last.Reply != nil {
			return AgyNative{Kind: AgyReply, Reply: *last.Reply}
		}
		return AgyNative{}
	}
	if at, ok := agy.LastRecordAt(jsonl); ok && within(at, now, AgyHookQuiet) {
		return AgyNative{Kind: AgyOngoing}
	}
	return AgyNative{}
}

func AgyHookRecent(ctx context.Context, store *db.CoreStore, botID string, now time.Time) bool {
	var last sql.NullString
	err := store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlAgyHookRecent, []any{botID}, &last)
		return err
	})
	return err == nil && last.Valid && within(last.String, now, AgyHookQuiet)
}

type LastAssistant struct {
	ID         string
	Content    string
	Source     string
	Incomplete bool
	TurnID     *string
}

func LastAssistantMessage(ctx context.Context, q db.CoreConn, conversationID string) (*LastAssistant, error) {
	var m LastAssistant
	var incomplete int64
	var turn sql.NullString
	found, err := scanOne(ctx, q, sqlLastAssistantMessage, []any{conversationID}, &m.ID, &m.Content, &m.Source, &incomplete, &turn)
	if err != nil || !found {
		return nil, err
	}
	m.Incomplete = incomplete != 0
	if turn.Valid {
		m.TurnID = &turn.String
	}
	return &m, nil
}

func RememberPaneCursor(ctx context.Context, q db.CoreConn, runID string, revision uint64, text string) error {
	_, err := q.ExecContext(ctx, sqlRememberPaneCursor, int64(revision), screen.TailHash(text), runID)
	return err
}

func scanOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Close()
}
