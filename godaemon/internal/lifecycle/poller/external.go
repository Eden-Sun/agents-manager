package poller

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var sqlLastOtherUserMessage = "SELECT " + db.UserTextSQL("m.") + ", t.status FROM messages m LEFT JOIN turns t ON t.id = m.turn_id\n" +
	"          WHERE m.conversation_id = ? AND " + db.UserSideSQL("m.") + " AND (m.turn_id IS NULL OR m.turn_id <> ?)\n" +
	"          ORDER BY m.created_at DESC, m.rowid DESC LIMIT 1"

type LiveApplyKind int

const (
	LiveApplyNone LiveApplyKind = iota
	LiveApplyOverlapped
	LiveApplyRecentTail
)

type LiveApply struct {
	Kind     LiveApplyKind
	SentLine *string
}

type ExternalHost interface {
	LiveApply(run ports.RunID, edge ports.MonoTime) LiveApply
	StartedByCLI(ctx context.Context, bot db.Bot, path string) bool
	ReadPane(ctx context.Context, run db.Run, source ports.PaneReadSource, lines uint32) (string, error)
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
}

type ExternalDeps struct {
	DB           *db.CoreStore
	Clock        ports.Clock
	Locks        ports.BotLock
	State        StoreState
	Relays       func() *agentrelay.Store
	Host         ExternalHost
	IdleEvidence func(ctx context.Context, run db.Run) bool
}

type ExternalTurns struct{ d ExternalDeps }

func NewExternalTurns(d ExternalDeps) *ExternalTurns { return &ExternalTurns{d: d} }

func (x *ExternalTurns) Begin(ctx context.Context, seen db.Run) {
	edge := x.d.Clock.MonoNow()
	bot, err := x.d.State.Bot(ctx, seen.BotID)
	if err != nil || bot == nil || kinds.IsAPI(bot.Kind) {
		return
	}
	guard, err := x.d.Locks.LockBot(ctx, seen.BotID)
	if err != nil {
		return
	}
	defer guard.Unlock()
	x.beginLocked(ctx, seen.ID, edge)
}

func (x *ExternalTurns) beginLocked(ctx context.Context, runID ports.RunID, edge ports.MonoTime) {
	run, err := x.d.State.Run(ctx, runID)
	if err != nil || run == nil || run.State != "running" {
		return
	}
	if turn, err := x.d.State.InFlightTurn(ctx, runID); err != nil || turn != nil {
		return
	}
	if run.AgentStatus == "working" && x.d.IdleEvidence != nil {
		if bot, err := x.d.State.Bot(ctx, run.BotID); err == nil && bot != nil && kinds.Harness(bot.Kind) == "claude" && x.d.IdleEvidence(ctx, *run) {
			slog.Info("suppressing external turn: pane screen proves idle while status is working", "run", runID)
			return
		}
	}
	prefetched, byCLI := false, false
	var echo *string
	look := func() {
		if byCLI = x.startedByCLI(ctx, *run); !byCLI {
			echo = x.paneEcho(ctx, *run)
		}
	}
	switch m := x.d.Host.LiveApply(runID, edge); m.Kind {
	case LiveApplyOverlapped:
		slog.Info("suppressing external turn overlapping live setting apply", "run", runID)
		return
	case LiveApplyRecentTail:
		look()
		prefetched = true
		var suppress bool
		switch {
		case m.SentLine != nil && echo != nil:
			suppress = strings.TrimSpace(*echo) == strings.TrimSpace(*m.SentLine)
		case echo == nil && run.AgentStatus != "working":
			suppress = true
		default:
			suppress = m.SentLine == nil && echo == nil
		}
		if suppress {
			slog.Info("suppressing external turn in recent tail of live apply", "run", runID)
			return
		}
	case LiveApplyNone:
	}
	conv, err := db.EnsureConversationID(ctx, x.d.DB, run.BotID)
	if err != nil {
		slog.Warn("could not get conversation for external turn", "bot", run.BotID, "error", err)
		return
	}
	turn := db.NewULID()
	if err := x.d.DB.Write(ctx, func(q db.CoreConn) error {
		return turnclose.InsertExternalTurn(ctx, q, turn, conv, runID, nil)
	}); err != nil {
		slog.Debug("external turn not opened", "run", runID, "error", err)
		return
	}
	slog.Info("external turn opened from pane activity", "run", runID, "turn", turn)
	if !prefetched {
		look()
	}
	if byCLI {
		slog.Info("external turn started by the CLI itself (task notification); no user message", "turn", turn)
	}
	if echo != nil && x.repeatsAnswered(ctx, conv, turn, *echo) {
		slog.Info("external turn: the echo on screen is the previous, answered prompt; not storing it again", "turn", turn)
		echo = nil
	}
	if echo != nil {
		m, err := insertEcho(ctx, x.d.DB, x.d.Relays(), run, conv, turn, *echo, "hook")
		if err != nil {
			slog.Warn("external prompt echo not stored", "turn", turn, "error", err)
		} else if m.ID != "" {
			x.d.Host.EmitMessageAdded(ctx, run.BotID, m)
		}
	}
	x.d.Host.EmitTurn(ctx, turn)
	x.d.Host.ArmProgress(ctx, runID, run.BotID, turn)
}

func (x *ExternalTurns) startedByCLI(ctx context.Context, run db.Run) bool {
	bot, err := x.d.State.Bot(ctx, run.BotID)
	return err == nil && bot != nil && run.TranscriptPath != nil && x.d.Host.StartedByCLI(ctx, *bot, *run.TranscriptPath)
}

func (x *ExternalTurns) paneEcho(ctx context.Context, run db.Run) *string {
	bot, err := x.d.State.Bot(ctx, run.BotID)
	if err != nil || bot == nil || run.PaneID == nil {
		return nil
	}
	text, err := x.d.Host.ReadPane(ctx, run, ports.PaneReadRecentUnwrapped, 160)
	if err != nil {
		return nil
	}
	if echo, ok := screen.LastPromptEchoText(bot.Kind, text); ok {
		return &echo
	}
	return nil
}

func (x *ExternalTurns) repeatsAnswered(ctx context.Context, conv, turn, incoming string) bool {
	var content string
	var status sql.NullString
	var found bool
	err := x.d.DB.Read(func(q db.CoreConn) (err error) {
		found, err = scanOne(ctx, q, sqlLastOtherUserMessage, []any{conv, turn}, &content, &status)
		return err
	})
	return err == nil && found && status.Valid && hookrecv.AnsweredStatus(status.String) && hookrecv.PromptTextsMatch(content, incoming)
}

func insertEcho(ctx context.Context, store *db.CoreStore, relays *agentrelay.Store, run *db.Run, conv, turn, text, source string) (db.Message, error) {
	var m db.Message
	err := store.Write(ctx, func(q db.CoreConn) (err error) {
		m, err = turnclose.InsertUserEcho(ctx, q, relays, run, conv, turn, text, source)
		return err
	})
	return m, err
}
