package compaction

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compactnote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	tailBytes         = 4 * 1024 * 1024
	warmCompactWindow = 15 * time.Minute
	dedupeWindow      = 120 * time.Second
)

type Host interface {
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	LastWarmCompactAt(ctx context.Context, bot ports.BotID) (*time.Time, error)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
	ScheduleFlushQueued(bot ports.BotID)
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type Recorder struct {
	DB    *db.CoreStore
	Clock ports.Clock
	Files ports.LocalFS
	Host  Host
}

func (r Recorder) since() string {
	return rstime.Time{Instant: r.Clock.Now().Add(-dedupeWindow)}.ISOMillis()
}

func (r Recorder) warmCompacted(ctx context.Context, bot ports.BotID) (bool, error) {
	at, err := r.Host.LastWarmCompactAt(ctx, bot)
	if err != nil || at == nil {
		return false, err
	}
	return r.Clock.Now().Sub(*at) < warmCompactWindow+time.Second, nil
}

func column(ctx context.Context, q db.CoreConn, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r Recorder) CodexScreenNote(ctx context.Context, bot ports.BotID, conversation, duration string, before int64) (string, bool, error) {
	warm, err := r.warmCompacted(ctx, bot)
	if err != nil || warm {
		return "", false, err
	}
	var recent []string
	if err := r.DB.Read(func(q db.CoreConn) error {
		recent, err = column(ctx, q, "SELECT content FROM messages WHERE conversation_id=? AND role='system'\n"+
			"         AND content LIKE 'Codex 已壓縮%' AND created_at>=? LIMIT 1", conversation, r.since())
		return err
	}); err != nil || len(recent) > 0 {
		return "", false, err
	}
	note := db.CodexCompactNotePrefix
	if duration != "" {
		note += " · " + duration
	}
	if size := compactnote.Range(before, 0); size != "" {
		note += " · " + size
	}
	if note == db.CodexCompactNotePrefix {
		return "Codex 已壓縮對話。", true, nil
	}
	return note, true, nil
}

func isCompactCommand(prompt string) bool {
	return prompt == "/compact" || strings.HasPrefix(prompt, "/compact ")
}

type ownTurn struct {
	id      ports.TurnID
	command bool
}

func compactionTurn(ctx context.Context, q db.CoreConn, run ports.RunID) (*ownTurn, error) {
	t, err := db.InFlightTurn(ctx, q, run)
	if err != nil || t == nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FILTER (WHERE role = 'user'), COUNT(*) FILTER (WHERE role <> 'user'),\n"+
		"       COUNT(*) FILTER (WHERE role = 'user' AND (trim(content) = '/compact' OR trim(content) LIKE '/compact %'))\n"+
		"  FROM messages WHERE turn_id = ?", t.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users, others, compactUsers int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&users, &others, &compactUsers)...); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	prompt := ""
	if t.PromptText != nil {
		prompt = strings.TrimSpace(*t.PromptText)
	}
	empty := t.Origin == "external" && prompt == "" && users == 0 && others == 0
	command := others == 0 && (isCompactCommand(prompt) || (prompt == "" && users > 0 && users == compactUsers))
	if !empty && !command {
		return nil, nil
	}
	return &ownTurn{id: t.ID, command: command}, nil
}

func isNote(content string) bool {
	return slices.ContainsFunc(db.CompactNotePrefixes[:], func(p string) bool { return strings.HasPrefix(content, p) })
}

func (r Recorder) Record(ctx context.Context, bot db.Bot, run db.Run, payload any, transcript *string) error {
	info := classify.Carried(payload)
	if info == nil && transcript != nil && r.Host.LocalTranscriptAllowed(ctx, bot, *transcript) {
		if tail, ok := transcriptread.ReadTail(ctx, r.Files, *transcript, tailBytes); ok {
			info = classify.FromTranscriptTail(tail)
		}
	}
	conv, err := db.EnsureConversationID(ctx, r.DB, bot.ID)
	if err != nil {
		return err
	}
	warm := false
	if info == nil || (info.Trigger == "manual" && !info.Idle) {
		if warm, err = r.warmCompacted(ctx, bot.ID); err != nil {
			return err
		}
	}
	var recent []string
	var own *ownTurn
	if err := r.DB.Read(func(q db.CoreConn) error {
		if recent, err = column(ctx, q, "SELECT content FROM messages WHERE conversation_id = ? AND role = 'system' AND created_at >= ?", conv, r.since()); err != nil {
			return err
		}
		own, err = compactionTurn(ctx, q, run.ID)
		return err
	}); err != nil {
		return err
	}
	writeNote := !warm && !slices.ContainsFunc(recent, isNote)
	if own != nil && own.command && info == nil {
		info = &classify.CompactInfo{Trigger: "manual"}
	}

	var closed ports.TurnID
	var message *db.Message
	if err := r.DB.Write(ctx, func(q db.CoreConn) error {
		var turnID *string
		if own != nil {
			outcome, err := turnctl.SetStatusOn(ctx, q, own.id, "in_flight", "completed", "Claude 壓縮對話開出的空回合")
			if err != nil {
				return err
			}
			if outcome.Kind == turnctl.Applied {
				closed, turnID = own.id, &own.id
			}
		}
		if !writeNote {
			return nil
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: turnID, Role: "system", Content: classify.NoteText(info), Source: "system"})
		message = &m
		return err
	}); err != nil {
		return err
	}
	if warm && info != nil && info.PostTokens != nil {
		if err := r.SettleAfter(ctx, bot.ID, *info.PostTokens, StatuslineSizeWindow); err != nil {
			return err
		}
	}
	slog.Info("claude compacted its conversation", "bot", bot.Name, "info", info, "warm", warm, "closed", closed, "noted", message != nil)
	if message != nil {
		r.Host.EmitMessageAdded(ctx, bot.ID, *message)
	}
	if closed != "" {
		r.Host.EmitTurn(ctx, closed)
		r.Host.ScheduleFlushQueued(bot.ID)
	}
	r.Host.EmitBotStatus(ctx, bot.ID)
	return nil
}
