package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	maxPromptAttachmentBytes = 5 * 1024 * 1024

	sqlPromptBotValid     = "SELECT EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL)"
	sqlPromptConversation = "SELECT id FROM conversations WHERE bot_id=?"
	sqlPromptNewConv      = "INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)"
	sqlPromptExisting     = "SELECT id,delivery,prompt_text,run_id,status FROM turns WHERE conversation_id=? AND client_request_id=?"
	sqlPromptUserRows     = "SELECT id,content,source,attachments_json FROM messages WHERE turn_id=? AND role='user' LIMIT 2"
	sqlPromptStoredReply  = "SELECT reply_quote_json FROM messages WHERE id=?"
	sqlPromptRunBelongs   = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=?)"
	sqlPromptAssistants   = "SELECT source,incomplete,rewound_at,conversation_id FROM messages WHERE turn_id=? AND role='assistant' LIMIT 2"
	sqlPromptRunningRun   = "SELECT r.id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.state='running'"
	sqlPromptSessionOwner = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
	sqlPromptInsertTurn   = "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,prompt_text,auto_resend,cache_ttl_secs) SELECT ?,?,?,'web','in_flight','pending',?,?,?,0,? WHERE EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id JOIN runs r ON r.bot_id=b.id JOIN conversations c ON c.bot_id=b.id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.id=? AND r.state='running' AND c.id=?)"
	sqlPromptInsertMsg    = "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,reply_quote_json,created_at) VALUES(?,?,?,'user',?,'web',?,?)"
	sqlPromptReadback     = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN messages m ON m.turn_id=t.id AND m.conversation_id=c.id WHERE t.id=? AND t.run_id=? AND t.client_request_id=? AND c.bot_id=? AND m.id=? AND m.role='user' AND m.content=?)"
	sqlFreshTarget        = "SELECT id,generation,COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', expires_at), expires_at)>? FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
)

type PromptErrorKind int

const (
	PromptUnconfirmed PromptErrorKind = iota + 1
	PromptRefused
	PromptModelChanged
)

type PromptError struct {
	Kind   PromptErrorKind
	Reason string
	From   string
	To     string
}

func (e *PromptError) Error() string {
	switch e.Kind {
	case PromptRefused:
		return e.Reason
	case PromptModelChanged:
		return "api_model_changed"
	case PromptUnconfirmed:
	}
	return "api_native_prompt_unconfirmed"
}

func (e PromptError) String() string {
	return fmt.Sprintf("PromptError { kind: %d, reason: %d bytes, from: %d bytes, to: %d bytes }", e.Kind, len(e.Reason), len(e.From), len(e.To))
}

func (e PromptError) GoString() string { return "runtime." + e.String() }

func (e PromptError) LogValue() slog.Value { return slog.StringValue(e.String()) }

var errPromptUnconfirmed = &PromptError{Kind: PromptUnconfirmed}

func promptRefused(reason string) *PromptError {
	return &PromptError{Kind: PromptRefused, Reason: reason}
}

type PromptAttachment struct {
	ID   string
	MIME string
	Size int64
}

func (a PromptAttachment) String() string {
	return fmt.Sprintf("PromptAttachment { id: %d bytes, mime: %d bytes, size: %d }", len(a.ID), len(a.MIME), a.Size)
}

func (a PromptAttachment) GoString() string { return "runtime." + a.String() }

func (a PromptAttachment) LogValue() slog.Value { return slog.StringValue(a.String()) }

type PromptAttachments interface {
	Resolve(ctx context.Context, bot string, ids []string) ([]PromptAttachment, error)
	BindTx(ctx context.Context, q db.CoreConn, messageID string, ids []string) error
}

type PromptDeps struct {
	Maintenance ports.MaintenancePort
	Attachments PromptAttachments
	Compose     func(text string, replyJSON *string) string
	Ports       SpawnPorts
	Publish     func(ctx context.Context, bot, messageID string)
}

func (PromptDeps) String() string { return "PromptDeps(<ports>)" }

func (PromptDeps) GoString() string { return "runtime.PromptDeps(<ports>)" }

func (PromptDeps) LogValue() slog.Value { return slog.StringValue("PromptDeps(<ports>)") }

func (d PromptDeps) ready() bool {
	return d.Maintenance != nil && d.Attachments != nil && d.Compose != nil && d.Ports != nil && d.Publish != nil
}

type promptOut struct {
	out ports.PromptOut
	err error
}

func (n *Native) Prompt(ctx context.Context, bot, text, crid string, cacheTTLSecs int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	if !n.ready() || !n.deps.Prompt.ready() {
		return ports.PromptOut{}, errPromptUnconfirmed
	}
	res := detached(n, ctx, promptOut{err: errPromptUnconfirmed}, func(ctx context.Context) promptOut {
		out, err := n.promptBody(ctx, bot, text, crid, cacheTTLSecs, attachments, replyJSON)
		return promptOut{out: out, err: err}
	})
	return res.out, res.err
}

func (n *Native) windowOpen(ctx context.Context) bool {
	held, unreadable, err := n.deps.Prompt.Maintenance.WindowHeld(ctx)
	return err == nil && held == nil && unreadable == nil
}

type promptExisting struct {
	turn, delivery, status string
	prompt, run            sql.NullString
}

var errPromptReplay = errors.New("api native prompt replay")

func (n *Native) promptBody(ctx context.Context, bot, text, crid string, cacheTTLSecs int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	rt, d := n.deps.Runtime, n.deps.Prompt
	none := ports.PromptOut{}
	sent := d.Compose(text, replyJSON)
	if cacheTTLSecs != 3600 {
		cacheTTLSecs = 300
	}
	if !rt.Ready() || rt.ShuttingDown() || strings.TrimSpace(text) == "" || strings.TrimSpace(crid) == "" {
		return none, errPromptUnconfirmed
	}
	if len(attachments) > 0 {
		items, err := d.Attachments.Resolve(ctx, bot, attachments)
		if err != nil {
			return none, promptRefused("unknown attachment")
		}
		var total int64
		for _, item := range items {
			switch item.MIME {
			case "image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf":
			default:
				return none, promptRefused("unsupported attachment format")
			}
			if item.Size > maxPromptAttachmentBytes {
				return none, promptRefused("attachment too large")
			}
			total += item.Size
			if total > maxPromptAttachmentBytes {
				return none, promptRefused("attachment too large")
			}
		}
	}
	lock, err := n.acquire(ctx, bot)
	if err != nil {
		return none, errPromptUnconfirmed
	}
	defer lock.Unlock()
	if rt.ExplicitRetireQuarantined(bot) {
		return none, errPromptUnconfirmed
	}
	maintenanceOpen := n.windowOpen(ctx)
	now := db.Now()
	var replay ports.PromptOut
	var refusal *PromptError
	var run, turn, message string
	written := false
	err = n.deps.Store.Write(ctx, func(q db.CoreConn) error {
		var valid bool
		if _, err := scanRow(ctx, q, sqlPromptBotValid, []any{bot}, &valid); err != nil || !valid {
			return errPromptUnconfirmed
		}
		var conversation string
		found, err := scanRow(ctx, q, sqlPromptConversation, []any{bot}, &conversation)
		if err != nil {
			return errPromptUnconfirmed
		}
		if !found {
			conversation = db.NewULID()
			if _, err := q.ExecContext(ctx, sqlPromptNewConv, conversation, bot, now); err != nil {
				return errPromptUnconfirmed
			}
		}
		var ex promptExisting
		found, err = scanRow(ctx, q, sqlPromptExisting, []any{conversation, crid}, &ex.turn, &ex.delivery, &ex.prompt, &ex.run, &ex.status)
		if err != nil {
			return errPromptUnconfirmed
		}
		if found {
			id, err := promptReplayOn(ctx, q, bot, conversation, text, sent, attachments, replyJSON, ex)
			if err != nil {
				return errPromptUnconfirmed
			}
			replay = ports.PromptOut{TurnID: ex.turn, MessageID: id, Delivery: ex.delivery}
			return errPromptReplay
		}
		if !maintenanceOpen {
			return errPromptUnconfirmed
		}
		found, err = scanRow(ctx, q, sqlPromptRunningRun, []any{bot}, &run)
		if err != nil || !found {
			return errPromptUnconfirmed
		}
		var old sql.NullString
		if _, err := scanRow(ctx, q, sqlPromptSessionOwner, []any{bot}, &old); err != nil {
			return errPromptUnconfirmed
		}
		if old.Valid && old.String != run {
			if _, err := ProveResumeOn(ctx, q, bot, old.String, &run); err != nil {
				refusal = promptResumeError(err)
				return refusal
			}
		}
		turn, message = db.NewULID(), db.NewULID()
		res, err := q.ExecContext(ctx, sqlPromptInsertTurn, turn, conversation, run, crid, now, sent, cacheTTLSecs, bot, run, conversation)
		if err != nil {
			return errPromptUnconfirmed
		}
		if changed, err := res.RowsAffected(); err != nil || changed != 1 {
			return errPromptUnconfirmed
		}
		if _, err := q.ExecContext(ctx, sqlPromptInsertMsg, message, conversation, turn, text, replyJSON, now); err != nil {
			return errPromptUnconfirmed
		}
		if len(attachments) > 0 && d.Attachments.BindTx(ctx, q, message, attachments) != nil {
			return errPromptUnconfirmed
		}
		if rt.ShuttingDown() {
			return errPromptUnconfirmed
		}
		written = true
		return nil
	})
	switch {
	case errors.Is(err, errPromptReplay):
		return replay, nil
	case refusal != nil:
		return none, refusal
	case !written:
		return none, errPromptUnconfirmed
	}
	committed := err == nil
	if committed && n.deps.Hooks.PendingLostAck != nil && n.deps.Hooks.PendingLostAck(crid) {
		committed = false
	}
	if !committed {
		_, _ = scalarExists(ctx, n.deps.Store, sqlPromptReadback, turn, run, crid, bot, message, text)
		return none, errPromptUnconfirmed
	}
	rt.race("api_native_prompt_after_pending_commit", crid)
	if !n.windowOpen(ctx) || rt.ShuttingDown() {
		return none, errPromptUnconfirmed
	}
	if !rt.Ready() || rt.SpawnNative(ctx, d.Ports, FullKey{BotID: bot, RunID: run, TurnID: turn}) != nil {
		return none, errPromptUnconfirmed
	}
	d.Publish(ctx, bot, message)
	return ports.PromptOut{TurnID: turn, MessageID: message, Delivery: "ok"}, nil
}

func promptResumeError(err error) *PromptError {
	var pe ResumeProofError
	if !errors.As(err, &pe) {
		return errPromptUnconfirmed
	}
	if pe.Kind == ResumeModelChanged {
		return &PromptError{Kind: PromptModelChanged, From: pe.From, To: pe.To}
	}
	if reason, ok := pe.StableReason(); ok {
		return promptRefused(reason)
	}
	return errPromptUnconfirmed
}

func promptReplayOn(ctx context.Context, q db.CoreConn, bot, conversation, text, sent string, attachments []string, replyJSON *string, ex promptExisting) (string, error) {
	type userRow struct {
		id, content, source string
		attachments         sql.NullString
	}
	var rows []userRow
	if err := eachRow(ctx, q, sqlPromptUserRows, []any{ex.turn}, func(r *sql.Rows) error {
		var u userRow
		if err := r.Scan(&u.id, &u.content, &u.source, &u.attachments); err != nil {
			return err
		}
		rows = append(rows, u)
		return nil
	}); err != nil {
		return "", err
	}
	if len(rows) != 1 || rows[0].content != text || !ex.prompt.Valid || ex.prompt.String != sent || rows[0].source != "web" {
		return "", errPromptUnconfirmed
	}
	var stored sql.NullString
	if found, err := scanRow(ctx, q, sqlPromptStoredReply, []any{rows[0].id}, &stored); err != nil || !found {
		return "", errPromptUnconfirmed
	}
	if stored.Valid != (replyJSON != nil) || (replyJSON != nil && stored.String != *replyJSON) {
		return "", errPromptUnconfirmed
	}
	var listed []struct {
		ID string `json:"id"`
	}
	if rows[0].attachments.Valid && json.Unmarshal([]byte(rows[0].attachments.String), &listed) != nil {
		listed = nil
	}
	ids := make([]string, 0, len(listed))
	for _, a := range listed {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, attachments) {
		return "", errPromptUnconfirmed
	}
	if ex.delivery != "ok" || ex.status != "completed" || !ex.run.Valid {
		return "", errPromptUnconfirmed
	}
	var belongs bool
	if _, err := scanRow(ctx, q, sqlPromptRunBelongs, []any{ex.run.String, bot}, &belongs); err != nil || !belongs {
		return "", errPromptUnconfirmed
	}
	type assistantRow struct {
		source, conversation string
		incomplete           int64
		rewound              sql.NullString
	}
	var assistants []assistantRow
	if err := eachRow(ctx, q, sqlPromptAssistants, []any{ex.turn}, func(r *sql.Rows) error {
		var a assistantRow
		if err := r.Scan(&a.source, &a.incomplete, &a.rewound, &a.conversation); err != nil {
			return err
		}
		assistants = append(assistants, a)
		return nil
	}); err != nil {
		return "", err
	}
	if len(assistants) != 1 || assistants[0].source != "transcript" || assistants[0].incomplete != 0 || assistants[0].rewound.Valid || assistants[0].conversation != conversation {
		return "", errPromptUnconfirmed
	}
	return rows[0].id, nil
}

func eachRow(ctx context.Context, q db.CoreConn, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

type FreshAvailability int

const (
	FreshUnavailable FreshAvailability = iota
	FreshNone
	FreshAvailable
)

func (n *Native) FreshTarget(ctx context.Context, botID string) (FreshAvailability, FreshTarget) {
	if !n.ready() {
		return FreshUnavailable, FreshTarget{}
	}
	rt, store := n.deps.Runtime, n.deps.Store
	live := func() *db.Bot {
		var bot *db.Bot
		err := store.Read(func(q db.CoreConn) (err error) { bot, err = db.Fetch[db.Bot](ctx, q, botID); return })
		if err != nil || bot == nil || !kinds.IsAPI(bot.Kind) || bot.DeletedAt != nil {
			return nil
		}
		return bot
	}
	if live() == nil {
		return FreshUnavailable, FreshTarget{}
	}
	gateCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	release, err := rt.BotGate(gateCtx, botID)
	cancel()
	if err != nil {
		return FreshUnavailable, FreshTarget{}
	}
	defer release()
	bot := live()
	if bot == nil || !rt.Ready() || rt.ShuttingDown() || rt.ExplicitRetireQuarantined(bot.ID) {
		return FreshUnavailable, FreshTarget{}
	}
	var project *db.Project
	err = store.Read(func(q db.CoreConn) (err error) { project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID); return })
	if err != nil || project == nil || project.DeletedAt != nil || project.HandedOffTo != nil {
		return FreshUnavailable, FreshTarget{}
	}
	var target FreshTarget
	var unexpired sql.NullBool
	found := false
	err = store.Read(func(q db.CoreConn) (err error) {
		found, err = scanRow(ctx, q, sqlFreshTarget, []any{db.Now(), bot.ID}, &target.SessionID, &target.Generation, &unexpired)
		return
	})
	switch {
	case err != nil:
		return FreshUnavailable, FreshTarget{}
	case !found:
		return FreshNone, FreshTarget{}
	case unexpired.Valid && unexpired.Bool && target.Generation > 0:
		return FreshAvailable, target
	}
	return FreshUnavailable, FreshTarget{}
}
