package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

type AnswerNoteInserter interface {
	InsertSystemNote(ctx context.Context, conversation, text string) error
}

var answerLocks sync.Map
var answerConsumed sync.Map

func answerLockFor(botID string) *sync.Mutex {
	m, _ := answerLocks.LoadOrStore(botID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func init() {
	deps.RouteGroup("/api/bots/{id}/answer-prompt", Group, deps.UserAndBot, ready(answerPromptRoute))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/answer-prompt", Group, deps.UserAndBot, ready(answerPromptWrite))
}

func (rt *Runtime) readAnswerMenu(ctx context.Context, id string) (db.Bot, db.Run, tuiprompts.AnswerableMenu, *tuiprompts.AnswerRefusal, error) {
	bot, err := botByID(ctx, rt.Store, id)
	if err != nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, up(err)
	}
	if bot == nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, notFound("bot")
	}
	run, err := activeRun(ctx, rt.Store, id)
	if err != nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, up(err)
	}
	if run == nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, notFound("run")
	}
	if rt.Terminal == nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, notWired("terminal")
	}
	if run.PaneID == nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, notFound("pane")
	}
	client, ok := rt.Terminal.ClientForRun(ctx, *run)
	if !ok || client == nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, upMsg(fmt.Sprintf("no Herdr session is available for run `%s`", run.ID))
	}
	got, err := client.PaneRead(*run.PaneID, "visible", 200)
	if err != nil {
		return db.Bot{}, db.Run{}, tuiprompts.AnswerableMenu{}, nil, up(err)
	}
	menu, refusal := tuiprompts.ParseAnswerableMenu(got.Text, bot.Kind)
	return *bot, *run, menu, refusal, nil
}

func answerMenuBody(menu tuiprompts.AnswerableMenu) map[string]any {
	options := make([]any, 0, len(menu.Options))
	for i, o := range menu.Options {
		options = append(options, map[string]any{
			"index":          i + 1,
			"label":          o.Label,
			"requires_text":  o.RequiresText,
			"current_cursor": i+1 == menu.Cursor,
		})
	}
	return map[string]any{
		"supported":   true,
		"kind":        menu.Kind,
		"question":    menu.Question,
		"page":        menu.Page,
		"cursor":      menu.Cursor,
		"options":     options,
		"fingerprint": menu.Fingerprint(),
	}
}

func dropAnswerConsumedForRun(runID, keepFingerprint string) {
	prefix := runID + "\x00"
	keep := prefix + keepFingerprint
	answerConsumed.Range(func(k, _ any) bool {
		key, _ := k.(string)
		if strings.HasPrefix(key, prefix) && key != keep {
			answerConsumed.Delete(key)
		}
		return true
	})
}

func answerPromptRoute(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	_, run, menu, refusal, err := rt.readAnswerMenu(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if refusal != nil {
		dropAnswerConsumedForRun(run.ID, "")
	} else {
		dropAnswerConsumedForRun(run.ID, menu.Fingerprint())
	}
	if refusal != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"supported": false,
			"reason":    refusal.Reason,
			"message":   refusal.Message,
		})
		return
	}
	writeJSON(w, http.StatusOK, answerMenuBody(menu))
}

func answerPromptWrite(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var b struct {
		_           struct{} `serde:"AnswerPromptIn"`
		Option      int      `json:"option"`
		Fingerprint string   `json:"fingerprint"`
	}
	if !decodeJSON(w, r, &b) {
		return
	}
	if b.Option < 1 {
		writeErr(w, bad("option must be at least 1"))
		return
	}
	if strings.TrimSpace(b.Fingerprint) == "" {
		writeErr(w, bad("fingerprint required"))
		return
	}
	if rt.Typist == nil {
		writeErr(w, notWired("typist"))
		return
	}
	id := r.PathValue("id")
	ctx := r.Context()
	lock := answerLockFor(id)
	lock.Lock()
	defer lock.Unlock()

	bot, run, menu, refusal, err := rt.readAnswerMenu(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if refusal != nil {
		dropAnswerConsumedForRun(run.ID, "")
		writeErr(w, conflict(refusal.Reason, map[string]any{"message": refusal.Message, "supported": false}))
		return
	}
	fingerprint := menu.Fingerprint()
	dropAnswerConsumedForRun(run.ID, fingerprint)
	if fingerprint != b.Fingerprint {
		writeErr(w, conflict("question_changed", map[string]any{
			"message":             "問題已變更或消失，請重新讀畫面再代答",
			"current_fingerprint": fingerprint,
		}))
		return
	}
	if b.Option > len(menu.Options) {
		writeErr(w, bad(fmt.Sprintf("option %d out of range (1..%d)", b.Option, len(menu.Options))))
		return
	}
	choice := menu.Options[b.Option-1]
	if choice.RequiresText {
		writeErr(w, conflict("option_requires_text", map[string]any{
			"message": fmt.Sprintf("第 %d 個選項「%s」需要輸入文字，代答只送選項、不送文字，請使用者在終端回答", b.Option, choice.Label),
		}))
		return
	}
	key := run.ID + "\x00" + fingerprint
	if _, done := answerConsumed.Load(key); done {
		writeErr(w, conflict("already_answered", map[string]any{
			"message": "這題已經代答過（指紋只能送一次），請重新讀畫面確認目前問題",
		}))
		return
	}

	callerID, callerBot := principalOf(r.Context()).CallerBot()
	callerLabel := "使用者"
	if callerBot {
		if who, err := botByID(ctx, rt.Store, callerID); err == nil && who != nil {
			callerLabel = who.Name
		}
	}
	keys := menu.Keys(b.Option)
	runID := run.ID
	if err := rt.Typist.SendKeys(ctx, id, keys, &runID); err != nil {
		writeErr(w, err)
		return
	}
	answerConsumed.Store(key, struct{}{})
	slog.Info("manager answered on-screen prompt",
		"caller_bot_id", callerID, "target_bot_id", id,
		"question", truncateRunes(menu.Question, 200), "option", b.Option, "label", truncateRunes(choice.Label, 100))
	rt.noteManagerAnswer(ctx, bot, callerLabel, menu, b.Option, choice.Label)
	writeJSON(w, http.StatusOK, map[string]any{
		"answered":    true,
		"option":      b.Option,
		"label":       choice.Label,
		"question":    menu.Question,
		"fingerprint": fingerprint,
		"keys":        keys,
	})
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (rt *Runtime) noteManagerAnswer(ctx context.Context, target db.Bot, callerLabel string, menu tuiprompts.AnswerableMenu, option int, label string) {
	if rt.AnswerNotes == nil {
		return
	}
	var conversation string
	err := rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM conversations WHERE bot_id = ?", target.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&conversation)
		}
		return rows.Err()
	})
	if err != nil || conversation == "" {
		slog.Warn("manager answer note: conversation lookup failed", "target_bot_id", target.ID, "error", err)
		return
	}
	text := fmt.Sprintf("管理者 %s 代答了畫面上的選項問題：「%s」→ 選擇「%s」（第 %d 個選項）。", callerLabel, truncateRunes(menu.Question, 200), truncateRunes(label, 100), option)
	if err := rt.AnswerNotes.InsertSystemNote(ctx, conversation, text); err != nil {
		slog.Warn("manager answer note insert failed", "target_bot_id", target.ID, "error", err)
	}
}
