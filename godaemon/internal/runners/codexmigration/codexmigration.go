package codexmigration

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	WaitingHint           = "Codex 正停在模型升級提示，請到「終端」選 Try new model 或 Use existing model。daemon 不替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	UpdateWaitingHint     = "Codex 更新提示等待選擇：啟動時跳出「Update available」選單（預設選 1. Update now）擋在輸入列前面。請到「終端」選 2. Skip（或 3. Skip until next version）；daemon 不替你選更新，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	RateLimitWaitingHint  = "Codex 正在問要不要為了降低額度消耗切換模型；請到「終端」選擇，daemon 不會替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	HookReviewWaitingHint = "Codex 停在「Hooks need review」審核框（有新的或改過的 hook 還沒信任），擋在輸入列前面，訊息送不進去。重新啟動這顆 bot 即可（AG Man 啟動時會清掉自己留下、未信任的 hook；不會自動按鍵，也不會把訊息打進審核框）；排隊的訊息會在重啟後繼續送出。"
	ClosedNote            = "Codex 擋住輸入列的提示已關閉，排隊的訊息可繼續送出。"
)

const Settle = 800 * time.Millisecond

const (
	sqlCASAgentStatus = "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?"
	sqlIsCurrentRun   = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running'))"
	sqlLastMessage    = "SELECT role, content FROM messages WHERE conversation_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1"
)

type Dialog int

const (
	Migration Dialog = iota + 1
	UpdateMenu
	RateLimitSwitch
	HookReview
)

func DialogOf(screen string) (Dialog, bool) {
	switch {
	case delivery.ReviewOpen(screen):
		return HookReview, true
	case tuiprompts.IsCodexModelMigrationPrompt(screen):
		return Migration, true
	case codexupdate.UpdateMenuOpen(screen):
		return UpdateMenu, true
	case live.RateLimitSwitchPromptOpen(screen):
		return RateLimitSwitch, true
	}
	return 0, false
}

type Reason struct {
	Code string
	Text string
}

func (d Dialog) Reason() Reason {
	switch d {
	case Migration:
		return Reason{Code: "codex_migration", Text: "codex 模型升級提示等待選擇"}
	case UpdateMenu:
		return Reason{Code: "codex_update_menu", Text: "codex 更新提示等待選擇"}
	case RateLimitSwitch:
		return Reason{Code: "rate_limit_switch", Text: "codex 額度換模型建議等待選擇"}
	case HookReview:
		return Reason{Code: "codex_hook_review", Text: "codex hook 審核框擋住輸入（重新啟動即可）"}
	}
	return Reason{}
}

func (d Dialog) Hint() string {
	switch d {
	case Migration:
		return WaitingHint
	case UpdateMenu:
		return UpdateWaitingHint
	case RateLimitSwitch:
		return RateLimitWaitingHint
	case HookReview:
		return HookReviewWaitingHint
	}
	return ""
}

type episode struct {
	forcedFrom *string
	closing    bool
	dialog     Dialog
}

type MessageInserter interface {
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type CwdPrompt interface {
	AnswerIfShown(ctx context.Context, run db.Run) (bool, error)
}

type Deps struct {
	Store             *db.CoreStore
	Panes             ports.RunPaneReader
	Locks             ports.BotLock
	Tasks             ports.BgTasks
	Messages          MessageInserter
	CwdPrompt         CwdPrompt
	EmitBotStatus     func(ctx context.Context, bot string)
	BotStatusChanged  func(ctx context.Context, bot string)
	OnChildBlocked    func(run db.Run)
	ChildAlertsForget func(bot string)
	FlushQueued       func(bot string)
	Sleep             func(ctx context.Context, d time.Duration) bool
}

type Tracker struct {
	d    Deps
	ctx  context.Context
	mu   sync.Mutex
	open map[string]*episode
}

func New(ctx context.Context, d Deps) (*Tracker, error) {
	if d.Store == nil || d.Panes == nil || d.Locks == nil || d.Tasks == nil || d.Messages == nil || d.CwdPrompt == nil ||
		d.EmitBotStatus == nil || d.BotStatusChanged == nil || d.OnChildBlocked == nil || d.ChildAlertsForget == nil || d.FlushQueued == nil {
		return nil, errors.New("codexmigration: missing dependency")
	}
	if d.Sleep == nil {
		d.Sleep = sleep
	}
	return &Tracker{d: d, ctx: ctx, open: map[string]*episode{}}, nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (t *Tracker) RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.open {
		if !keep[id] {
			delete(t.open, id)
		}
	}
}

func (t *Tracker) OpenDialog(runID string) (Dialog, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.open[runID]; ok && !e.closing {
		return e.dialog, true
	}
	return 0, false
}

func (t *Tracker) IsOpen(runID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.open[runID]
	return ok
}

func (t *Tracker) OnBlocked(run db.Run) {
	t.d.Tasks.Go(t.ctx, "codex migration observe", func(ctx context.Context) {
		if t.d.Sleep(ctx, Settle) {
			t.Observe(ctx, run)
		}
	})
}

func (t *Tracker) botKind(ctx context.Context, id string) (string, bool) {
	var bot *db.Bot
	if err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	}); err != nil || bot == nil {
		return "", false
	}
	return bot.Kind, true
}

func (t *Tracker) Observe(ctx context.Context, run db.Run) {
	if kind, ok := t.botKind(ctx, run.BotID); !ok || kind != "codex" {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, err := t.d.Panes.ReadRunPane(ctx, ports.BotID(run.BotID), (*ports.SessionID)(run.HerdrSession), *run.PaneID, ports.PaneReadVisible, 80)
	if err != nil || screen == nil {
		return
	}
	if delivery.CwdPromptOpen(*screen) && t.answerCwdPrompt(ctx, run) {
		return
	}
	t.ObserveScreen(ctx, run, *screen)
}

func (t *Tracker) answerCwdPrompt(ctx context.Context, run db.Run) bool {
	guard, ok := t.d.Locks.TryLockBot(ports.BotID(run.BotID))
	if !ok {
		return false
	}
	defer guard.Unlock()
	answered, err := t.d.CwdPrompt.AnswerIfShown(ctx, run)
	if err != nil || !answered {
		return false
	}
	t.d.BotStatusChanged(ctx, run.BotID)
	t.d.FlushQueued(run.BotID)
	return true
}

func (t *Tracker) cas(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	var n int64
	err := t.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlCASAgentStatus, next, run.ID, run.BotID, run.PaneID, expected)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

func (t *Tracker) isCurrent(ctx context.Context, run db.Run) (bool, error) {
	var ok bool
	err := t.d.Store.Read(func(q db.CoreConn) error {
		_, err := queryOne(ctx, q, sqlIsCurrentRun, []any{run.ID, run.BotID, run.PaneID}, &ok)
		return err
	})
	return ok, err
}

func (t *Tracker) ObserveScreen(ctx context.Context, run db.Run, screen string) {
	if dialog, ok := DialogOf(screen); ok {
		t.observeDialog(ctx, run, dialog)
		return
	}
	t.observeClosed(ctx, run)
}

func (t *Tracker) observeDialog(ctx context.Context, run db.Run, dialog Dialog) {
	if run.AgentStatus == "blocked" {
		if ok, _ := t.cas(ctx, run, "blocked", "blocked"); !ok {
			return
		}
		if t.notifyOnce(ctx, run, dialog) {
			if dialog == HookReview {
				t.mu.Lock()
				if e, ok := t.open[run.ID]; ok && e.forcedFrom == nil {
					idle := "idle"
					e.forcedFrom = &idle
				}
				t.mu.Unlock()
			}
			t.d.EmitBotStatus(ctx, run.BotID)
		}
		return
	}
	previous := run.AgentStatus
	if ok, _ := t.cas(ctx, run, previous, "blocked"); !ok {
		return
	}
	t.notifyOnce(ctx, run, dialog)
	t.mu.Lock()
	if e, ok := t.open[run.ID]; ok && e.forcedFrom == nil {
		e.forcedFrom = &previous
	}
	t.mu.Unlock()
	t.d.EmitBotStatus(ctx, run.BotID)
	t.d.OnChildBlocked(run)
}

func (t *Tracker) beginClose(runID string) (forcedFrom *string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, found := t.open[runID]
	if !found || e.closing {
		return nil, false
	}
	e.closing = true
	return e.forcedFrom, true
}

func (t *Tracker) drop(runID string) {
	t.mu.Lock()
	delete(t.open, runID)
	t.mu.Unlock()
}

func (t *Tracker) reopen(runID string) {
	t.mu.Lock()
	if e, ok := t.open[runID]; ok {
		e.closing = false
	}
	t.mu.Unlock()
}

func (t *Tracker) observeClosed(ctx context.Context, run db.Run) {
	forcedFrom, ok := t.beginClose(run.ID)
	if !ok {
		return
	}
	resolved, statusChanged := false, false
	if forcedFrom != nil {
		restored, err := t.cas(ctx, run, "blocked", *forcedFrom)
		switch {
		case err != nil:
			slog.Warn("could not restore synthetic Codex migration blocked status", "run", run.ID, "error", err)
		case restored:
			resolved, statusChanged = true, true
		default:
			current, err := t.isCurrent(ctx, run)
			switch {
			case err != nil:
				slog.Warn("could not verify current Codex migration run", "run", run.ID, "error", err)
			case !current:
				t.drop(run.ID)
				return
			default:
				resolved = true
			}
		}
	} else {
		if current, err := t.isCurrent(ctx, run); err != nil || !current {
			t.drop(run.ID)
			return
		}
		resolved = true
	}
	if !resolved {
		t.reopen(run.ID)
		return
	}
	t.drop(run.ID)
	slog.Info("Codex 擋住輸入列的提示已關閉", "run", run.ID, "bot", run.BotID)
	if conversation, err := db.EnsureConversationID(ctx, t.d.Store, run.BotID); err == nil {
		_, _ = t.d.Messages.Insert(ctx, systemNote(conversation, ClosedNote))
	}
	if statusChanged {
		t.d.EmitBotStatus(ctx, run.BotID)
	}
	t.d.ChildAlertsForget(run.BotID)
	t.d.FlushQueued(run.BotID)
}

func systemNote(conversation, content string) messages.NewMessage {
	return messages.NewMessage{ConversationID: conversation, Role: "system", Content: content, Source: "system"}
}

func (t *Tracker) notifyOnce(ctx context.Context, run db.Run, dialog Dialog) bool {
	t.mu.Lock()
	if e, ok := t.open[run.ID]; ok {
		if e.closing || e.dialog == dialog {
			t.mu.Unlock()
			return false
		}
		e.dialog = dialog
	} else {
		t.open[run.ID] = &episode{dialog: dialog}
	}
	t.mu.Unlock()
	slog.Warn("Codex dialog is waiting for a user choice", "run", run.ID, "bot", run.BotID, "dialog", dialog.Reason().Code)
	conversation, err := db.EnsureConversationID(ctx, t.d.Store, run.BotID)
	if err != nil {
		slog.Warn("could not post the Codex model migration notice", "run", run.ID, "error", err)
		return true
	}
	var role, content string
	var found bool
	err = t.d.Store.Read(func(q db.CoreConn) (err error) {
		found, err = queryOne(ctx, q, sqlLastMessage, []any{conversation}, &role, &content)
		return err
	})
	if err == nil && found && role == "system" && content == dialog.Hint() {
		return true
	}
	_, _ = t.d.Messages.Insert(ctx, systemNote(conversation, dialog.Hint()))
	return true
}

func queryOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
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
