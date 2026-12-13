package poller

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	idleTranscriptSyncDelay = 2 * time.Second
	echoBeforeReply         = 2 * time.Millisecond

	sqlConversationMessageCount = "SELECT COUNT(*) FROM messages WHERE conversation_id = ?"
	sqlNewestMessageAt          = "SELECT created_at FROM messages WHERE conversation_id=? ORDER BY created_at DESC LIMIT 1"
	sqlInsertHooklessTurn       = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at)\n" +
		"         VALUES (?,?,?,'external',?,'ok',?,?)"
)

type HooklessDeps struct {
	Fallback *Fallbacker
	State    StoreState
	Clock    ports.Clock
	Locks    ports.BotLock
	Tasks    ports.BgTasks
	Relays   func() *agentrelay.Store
	Sync     func(ctx context.Context, run ports.RunID) (transcript.Synced, error)
}

type Hookless struct{ d HooklessDeps }

func NewHookless(d HooklessDeps) *Hookless { return &Hookless{d: d} }

func (h *Hookless) Capture(ctx context.Context, run ports.RunID, bot ports.BotID, seed bool) (bool, error) {
	guard, err := h.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return false, err
	}
	defer guard.Unlock()
	return h.CaptureLocked(ctx, run, seed)
}

func (h *Hookless) CaptureLocked(ctx context.Context, runID ports.RunID, seed bool) (bool, error) {
	f := h.d.Fallback
	run, err := h.d.State.Run(ctx, runID)
	if err != nil || run == nil {
		return false, err
	}
	bot, err := h.d.State.Bot(ctx, run.BotID)
	if err != nil || bot == nil || !IsHookless(bot, run) || run.State != "running" || run.AgentStatus == "blocked" {
		return false, err
	}
	if turn, err := h.d.State.InFlightTurn(ctx, runID); err != nil || turn != nil {
		return false, err
	}
	switch kinds.Harness(bot.Kind) {
	case "grok", "agy", "claude":
		synced, err := h.d.Sync(ctx, runID)
		if err != nil {
			slog.Warn("transcript unreadable; falling back to the pane", "run", runID, "error", err)
		} else if !synced.Unavailable {
			return synced.Imported > 0, nil
		}
	}
	if run.PaneID == nil {
		return false, nil
	}
	conv, err := db.EnsureConversationID(ctx, f.d.DB, run.BotID)
	if err != nil {
		return false, err
	}
	if seed {
		var n int64
		if err := f.read(ctx, func(q db.CoreConn) error {
			_, err := scanOne(ctx, q, sqlConversationMessageCount, []any{conv}, &n)
			return err
		}); err != nil || n > 0 {
			return false, err
		}
	}
	client, err := f.d.Host.FallbackPane(ctx, *run)
	if err != nil {
		return false, fmt.Errorf("no Herdr session is available for run `%s`: %w", run.ID, err)
	}
	if client == nil {
		return false, fmt.Errorf("no Herdr session is available for run `%s`", run.ID)
	}
	read, err := client.Read(ctx, *run.PaneID, ports.PaneReadRecentUnwrapped, 200)
	if err != nil {
		return false, err
	}
	if _, cold := tuiprompts.ColdResumeChoice(read.Text); cold || tuiprompts.AwaitsMenuChoice(read.Text) {
		return false, nil
	}
	remember := func() error {
		return f.d.DB.Write(ctx, func(q db.CoreConn) error {
			return RememberPaneCursor(ctx, q, runID, read.Revision, read.Text)
		})
	}
	fresh := screen.SliceAfterCursor(read.Text, run.LastReadTailHash)
	echo, hasEcho := screen.LastPromptEchoText(bot.Kind, fresh)
	if run.LastReadTailHash == nil && !hasEcho {
		return false, remember()
	}
	reply, native := "", false
	if bot.Kind == "codex" {
		since, err := h.newestMessageAt(ctx, conv, run.StartedAt)
		if err != nil {
			return false, err
		}
		reply, native = f.codexHooklessReply(ctx, *bot, *run, since)
	}
	if !native {
		reply = f.extract(bot.Kind, fresh)
		if hasEcho {
			reply = StripEchoedPrompt(reply, echo)
		}
	}
	if strings.TrimSpace(reply) == "" || IsShredded(reply) || bot.Kind == "grok" && transcript.IsStartupScreen(reply) {
		return false, remember()
	}
	var prev *LastAssistant
	if err := f.read(ctx, func(q db.CoreConn) (err error) {
		prev, err = LastAssistantMessage(ctx, q, conv)
		return err
	}); err != nil {
		return false, err
	}
	if prev != nil && screen.IsSameOrNearlySameReply(prev.Content, reply) {
		return false, remember()
	}
	reply = TruncateHooklessReply(reply)
	status, source := "completed_fallback", "terminal_fallback"
	turn, now := db.NewULID(), db.Now()
	if native {
		status, source = "completed", "transcript"
		slog.Info("codex reply recovered from rollout", "bot", bot.Name, "turn", turn, "via", "rollout_fallback", "len", len(reply), "hook_missing", true)
	}
	if err := f.d.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlInsertHooklessTurn, turn, conv, runID, status, now, now)
		return err
	}); err != nil {
		return false, err
	}
	if hasEcho {
		m, err := insertEcho(ctx, f.d.DB, h.d.Relays(), run, conv, turn, echo, "terminal_fallback")
		if err != nil {
			return false, err
		}
		if m.ID != "" {
			f.d.Host.EmitMessageAdded(ctx, run.BotID, m)
		}
		if err := h.d.Clock.Sleep(ctx, echoBeforeReply); err != nil {
			return false, err
		}
	}
	var added db.Message
	if err := f.d.DB.Write(ctx, func(q db.CoreConn) (err error) {
		added, err = messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turn, Role: "assistant", Content: reply, Source: source, Incomplete: !native, Snapshot: &read.Text})
		return err
	}); err != nil {
		return false, err
	}
	f.d.Host.EmitMessageAdded(ctx, run.BotID, added)
	if err := remember(); err != nil {
		return false, err
	}
	f.d.Host.EmitTurn(ctx, turn)
	f.afterFallbackReply(ctx, *bot, reply, native)
	slog.Info("hookless turn captured from the pane", "run", runID, "turn", turn, "bot", bot.Name, "seed", seed)
	return true, nil
}

func (h *Hookless) newestMessageAt(ctx context.Context, conv, fallback string) (string, error) {
	var at sql.NullString
	found := false
	err := h.d.State.Store.Read(func(q db.CoreConn) (err error) {
		found, err = scanOne(ctx, q, sqlNewestMessageAt, []any{conv}, &at)
		return err
	})
	if err != nil || !found || !at.Valid {
		return fallback, err
	}
	return at.String, nil
}

func (f *Fallbacker) codexHooklessReply(ctx context.Context, bot db.Bot, run db.Run, since string) (string, bool) {
	path, ok := f.localCodexLog(ctx, bot, run)
	if !ok || f.d.Rollouts == nil {
		return "", false
	}
	log, ok := f.d.Rollouts.ReadHooklessSuffix(ctx, path, bot.ID, run.ID, since)
	if !ok {
		return "", false
	}
	return codexrollout.CodexLatestReplySince(log, since)
}

func (h *Hookless) SyncIdleLocked(ctx context.Context, run ports.RunID) (bool, error) {
	if turn, err := h.d.State.InFlightTurn(ctx, run); err != nil || turn != nil {
		return false, err
	}
	synced, err := h.d.Sync(ctx, run)
	return err == nil && !synced.Unavailable && synced.Imported > 0, err
}

func (h *Hookless) Spawn(run ports.RunID, bot ports.BotID) {
	h.d.Tasks.Go(context.Background(), "idle-transcript-sync", func(ctx context.Context) {
		if h.d.Clock.Sleep(ctx, idleTranscriptSyncDelay) != nil {
			return
		}
		guard, err := h.d.Locks.LockBot(ctx, bot)
		if err != nil {
			return
		}
		defer guard.Unlock()
		if _, err := h.SyncIdleLocked(ctx, run); err != nil {
			slog.Warn("idle transcript sync failed", "run", run, "error", err)
		}
	})
}
