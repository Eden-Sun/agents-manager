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

type answerBotLock struct {
	mu   sync.Mutex
	refs int
}

type answerConsumedEntry struct {
	fingerprint string
	seq         uint64
}

type answerBook struct {
	mu       sync.Mutex
	locks    map[string]*answerBotLock
	consumed map[string]answerConsumedEntry
	seq      uint64
}

func newAnswerBook() *answerBook {
	return &answerBook{locks: map[string]*answerBotLock{}, consumed: map[string]answerConsumedEntry{}}
}

var answers = newAnswerBook()

const answerActiveRunsSQL = "SELECT id FROM runs WHERE state IN ('starting','running','stopping')"

func (b *answerBook) lock(botID string) func() {
	b.mu.Lock()
	l := b.locks[botID]
	if l == nil {
		l = &answerBotLock{}
		b.locks[botID] = l
	}
	l.refs++
	b.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		b.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(b.locks, botID)
		}
		b.mu.Unlock()
	}
}

func (b *answerBook) dropForRun(runID, keepFingerprint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.consumed[runID]; ok && e.fingerprint != keepFingerprint {
		delete(b.consumed, runID)
	}
}

func (b *answerBook) answered(runID, fingerprint string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.consumed[runID]
	return ok && e.fingerprint == fingerprint
}

func (b *answerBook) markAnswered(runID, fingerprint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	b.consumed[runID] = answerConsumedEntry{fingerprint: fingerprint, seq: b.seq}
}

func (b *answerBook) pruneEndedRuns(ctx context.Context, s *db.CoreStore) {
	b.mu.Lock()
	empty, seen := len(b.consumed) == 0, b.seq
	b.mu.Unlock()
	if empty || s == nil {
		return
	}
	active := map[string]bool{}
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, answerActiveRunsSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			active[id] = true
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("answer-prompt: could not list live runs; answered prompts kept", "error", err)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for runID, e := range b.consumed {
		if e.seq <= seen && !active[runID] {
			delete(b.consumed, runID)
		}
	}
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
		option := map[string]any{
			"index":          i + 1,
			"label":          o.Label,
			"requires_text":  o.RequiresText,
			"current_cursor": i+1 == menu.Cursor,
		}
		if len(o.KeySeq) > 0 {
			option["keys"] = o.KeySeq
		}
		options = append(options, option)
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

func answerPromptRoute(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	answers.pruneEndedRuns(r.Context(), rt.Store)
	_, run, menu, refusal, err := rt.readAnswerMenu(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if refusal != nil {
		answers.dropForRun(run.ID, "")
	} else {
		answers.dropForRun(run.ID, menu.Fingerprint())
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
	callerID, callerBot := principalOf(ctx).CallerBot()
	if callerBot && rt.OnPhone != nil && rt.OnPhone(id) {
		writeErr(w, conflict("phone_mode", map[string]any{"message": "這顆 bot 正在語音通話，畫面上的問題只能由使用者回答"}))
		return
	}
	answers.pruneEndedRuns(ctx, rt.Store)
	defer answers.lock(id)()

	bot, run, menu, refusal, err := rt.readAnswerMenu(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if refusal != nil {
		answers.dropForRun(run.ID, "")
		writeErr(w, conflict(refusal.Reason, map[string]any{"message": refusal.Message, "supported": false}))
		return
	}
	fingerprint := menu.Fingerprint()
	answers.dropForRun(run.ID, fingerprint)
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
	if answers.answered(run.ID, fingerprint) {
		writeErr(w, conflict("already_answered", map[string]any{
			"message": "這題已經代答過（指紋只能送一次），請重新讀畫面確認目前問題",
		}))
		return
	}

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
	answers.markAnswered(run.ID, fingerprint)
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
