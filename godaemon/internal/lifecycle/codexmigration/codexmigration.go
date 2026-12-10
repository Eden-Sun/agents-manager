package codexmigration

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
)

const (
	Settle     = 800 * time.Millisecond
	ClosedNote = "Codex 擋住輸入列的提示已關閉，排隊的訊息可繼續送出。"

	sqlCASStatus   = "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?"
	sqlIsCurrent   = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running'))"
	sqlLastMessage = "SELECT role, content FROM messages WHERE conversation_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1"

	codeHookReview = "codex_hook_review"
)

var reasonText = map[string]string{
	"codex_migration":   "codex 模型升級提示等待選擇",
	"codex_update_menu": "codex 更新提示等待選擇",
	"rate_limit_switch": "codex 額度換模型建議等待選擇",
	codeHookReview:      "codex hook 審核框擋住輸入（重新啟動即可）",
}

type Dialog struct {
	Code string
	Hint string
}

func DialogOf(screen string) (Dialog, bool) {
	code, hint, ok := composerdraft.CodexDialog(screen)
	return Dialog{Code: code, Hint: hint}, ok
}

func (d Dialog) Reason() blockedreason.Reason {
	return blockedreason.Reason{Code: d.Code, Text: reasonText[d.Code]}
}

type episode struct {
	forcedFrom *string
	closing    bool
	dialog     Dialog
}

type Deps struct {
	Store          *db.CoreStore
	BotKind        func(ctx context.Context, botID string) (string, bool)
	ReadPane       func(ctx context.Context, run db.Run, pane string) (string, bool)
	AnswerCwd      func(ctx context.Context, run db.Run, screen string) bool
	InsertSystem   func(ctx context.Context, conversation, content string) error
	EmitBotStatus  func(ctx context.Context, botID string)
	OnChildBlocked func(ctx context.Context, run db.Run)
	ForgetChild    func(botID string)
	FlushQueued    func(botID string)
	Go             func(ctx context.Context, name string, fn func(context.Context))
	Sleep          func(ctx context.Context, d time.Duration) error
}

type Tracker struct {
	D  Deps
	mu sync.Mutex
	ep map[string]*episode
}

func New(d Deps) *Tracker { return &Tracker{D: d, ep: map[string]*episode{}} }

func (t *Tracker) OpenDialog(runID string) (blockedreason.Reason, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.ep[runID]
	if !ok || e.closing {
		return blockedreason.Reason{}, false
	}
	return e.dialog.Reason(), true
}

func (t *Tracker) RetainRuns(active []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.ep {
		if !slices.Contains(active, id) {
			delete(t.ep, id)
		}
	}
}

func (t *Tracker) IsOpen(runID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.ep[runID]
	return ok
}

func (t *Tracker) OnBlocked(ctx context.Context, run db.Run) {
	if t.D.Go == nil || t.D.Sleep == nil {
		return
	}
	t.D.Go(ctx, "codex migration observe", func(ctx context.Context) {
		if t.D.Sleep(ctx, Settle) == nil {
			t.Observe(ctx, run)
		}
	})
}

func (t *Tracker) Observe(ctx context.Context, run db.Run) {
	if kind, ok := t.D.BotKind(ctx, run.BotID); !ok || kind != "codex" {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, ok := t.D.ReadPane(ctx, run, *run.PaneID)
	if !ok {
		return
	}
	if t.D.AnswerCwd != nil && t.D.AnswerCwd(ctx, run, screen) {
		t.emit(ctx, run.BotID)
		t.flush(run.BotID)
		return
	}
	t.ObserveScreen(ctx, run, screen)
}

func (t *Tracker) emit(ctx context.Context, bot string) {
	if t.D.EmitBotStatus != nil {
		t.D.EmitBotStatus(ctx, bot)
	}
}

func (t *Tracker) flush(bot string) {
	if t.D.FlushQueued != nil {
		t.D.FlushQueued(bot)
	}
}

func (t *Tracker) cas(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	var n int64
	err := t.D.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlCASStatus, next, run.ID, run.BotID, run.PaneID, expected)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

func (t *Tracker) isCurrent(ctx context.Context, run db.Run) (bool, error) {
	var current bool
	err := t.D.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlIsCurrent, run.ID, run.BotID, run.PaneID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&current)
		}
		return rows.Err()
	})
	return current, err
}

func (t *Tracker) ObserveScreen(ctx context.Context, run db.Run, screen string) {
	if dialog, ok := DialogOf(screen); ok {
		t.dialogOpen(ctx, run, dialog)
		return
	}
	t.dialogClosed(ctx, run)
}

func (t *Tracker) dialogOpen(ctx context.Context, run db.Run, dialog Dialog) {
	if run.AgentStatus == "blocked" {
		if ok, _ := t.cas(ctx, run, "blocked", "blocked"); ok && t.notifyOnce(ctx, run, dialog) {
			if dialog.Code == codeHookReview {
				t.mu.Lock()
				if e := t.ep[run.ID]; e != nil && e.forcedFrom == nil {
					idle := "idle"
					e.forcedFrom = &idle
				}
				t.mu.Unlock()
			}
			t.emit(ctx, run.BotID)
		}
		return
	}
	previous := run.AgentStatus
	if ok, _ := t.cas(ctx, run, previous, "blocked"); !ok {
		return
	}
	t.notifyOnce(ctx, run, dialog)
	t.mu.Lock()
	if e := t.ep[run.ID]; e != nil && e.forcedFrom == nil {
		e.forcedFrom = &previous
	}
	t.mu.Unlock()
	t.emit(ctx, run.BotID)
	if t.D.OnChildBlocked != nil {
		t.D.OnChildBlocked(ctx, run)
	}
}

func (t *Tracker) dialogClosed(ctx context.Context, run db.Run) {
	t.mu.Lock()
	e, ok := t.ep[run.ID]
	if !ok || e.closing {
		t.mu.Unlock()
		return
	}
	e.closing = true
	forcedFrom := e.forcedFrom
	t.mu.Unlock()
	drop := func() {
		t.mu.Lock()
		delete(t.ep, run.ID)
		t.mu.Unlock()
	}
	resolved, statusChanged := true, false
	if forcedFrom != nil {
		moved, err := t.cas(ctx, run, "blocked", *forcedFrom)
		switch {
		case err != nil:
			slog.Warn("could not restore synthetic Codex migration blocked status", "run", run.ID, "error", err)
			resolved = false
		case moved:
			statusChanged = true
		default:
			current, err := t.isCurrent(ctx, run)
			switch {
			case err != nil:
				slog.Warn("could not verify current Codex migration run", "run", run.ID, "error", err)
				resolved = false
			case !current:
				drop()
				return
			}
		}
	} else if current, _ := t.isCurrent(ctx, run); !current {
		drop()
		return
	}
	if !resolved {
		t.mu.Lock()
		if e := t.ep[run.ID]; e != nil {
			e.closing = false
		}
		t.mu.Unlock()
		return
	}
	drop()
	slog.Info("Codex 擋住輸入列的提示已關閉", "run", run.ID, "bot", run.BotID)
	if conv, err := db.EnsureConversationID(ctx, t.D.Store, run.BotID); err == nil && t.D.InsertSystem != nil {
		if err := t.D.InsertSystem(ctx, conv, ClosedNote); err != nil {
			slog.Warn("could not post the Codex dialog closed note", "run", run.ID, "error", err)
		}
	}
	if statusChanged {
		t.emit(ctx, run.BotID)
	}
	if t.D.ForgetChild != nil {
		t.D.ForgetChild(run.BotID)
	}
	t.flush(run.BotID)
}

func (t *Tracker) notifyOnce(ctx context.Context, run db.Run, dialog Dialog) bool {
	t.mu.Lock()
	e, ok := t.ep[run.ID]
	switch {
	case ok && (e.closing || e.dialog == dialog):
		t.mu.Unlock()
		return false
	case ok:
		e.dialog = dialog
	default:
		t.ep[run.ID] = &episode{dialog: dialog}
	}
	t.mu.Unlock()
	slog.Warn("Codex dialog is waiting for a user choice", "run", run.ID, "bot", run.BotID, "dialog", dialog.Code)
	conv, err := db.EnsureConversationID(ctx, t.D.Store, run.BotID)
	if err != nil {
		slog.Warn("could not post the Codex model migration notice", "run", run.ID, "error", err)
		return true
	}
	var role, content string
	found := false
	_ = t.D.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLastMessage, conv)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(&role, &content)
		}
		return rows.Err()
	})
	if found && role == "system" && content == dialog.Hint {
		return true
	}
	if t.D.InsertSystem != nil {
		if err := t.D.InsertSystem(ctx, conv, dialog.Hint); err != nil {
			slog.Warn("could not post the Codex model migration notice", "run", run.ID, "error", err)
		}
	}
	return true
}
