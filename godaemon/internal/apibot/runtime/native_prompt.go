package runtime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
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
	sqlPromptExisting     = "SELECT id,delivery,prompt_text,run_id,status,start_error FROM turns WHERE conversation_id=? AND client_request_id=?"
	sqlPromptUserRows     = "SELECT id,content,source,attachments_json FROM messages WHERE turn_id=? AND role='user' LIMIT 2"
	sqlPromptStoredReply  = "SELECT reply_quote_json FROM messages WHERE id=?"
	sqlPromptRunBelongs   = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=?)"
	sqlPromptAssistants   = "SELECT source,incomplete,rewound_at,conversation_id FROM messages WHERE turn_id=? AND role='assistant' LIMIT 2"
	sqlPromptRunningRun   = "SELECT r.id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.state='running'"
	sqlPromptSessionOwner = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
	sqlPromptInsertTurn   = "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,prompt_text,auto_resend,cache_ttl_secs) SELECT ?,?,?,'web','in_flight','pending',?,?,?,0,? WHERE EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id JOIN runs r ON r.bot_id=b.id JOIN conversations c ON c.bot_id=b.id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.id=? AND r.state='running' AND c.id=?) AND NOT EXISTS(SELECT 1 FROM relay_requests WHERE id=? AND state<>'pending')"
	sqlPromptInsertMsg    = "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,reply_quote_json,created_at) VALUES(?,?,?,'user',?,'web',?,?)"
	sqlPromptRunBusy      = "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=? AND status='in_flight')"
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
	Name string
	MIME string
	Size int64
	Path string
}

func (a PromptAttachment) String() string {
	return fmt.Sprintf("PromptAttachment { id: %d bytes, name: %d bytes, mime: %d bytes, size: %d, path: %d bytes }", len(a.ID), len(a.Name), len(a.MIME), a.Size, len(a.Path))
}

func (a PromptAttachment) GoString() string { return "runtime." + a.String() }

func (a PromptAttachment) LogValue() slog.Value { return slog.StringValue(a.String()) }

type PromptAttachments interface {
	Resolve(ctx context.Context, bot string, ids []string) ([]PromptAttachment, error)
	BindTx(ctx context.Context, q db.CoreConn, messageID string, items []PromptAttachment) error
}

type NativeSpawner interface {
	SpawnNative(ctx context.Context, key FullKey) error
	RefuseNative(ctx context.Context, key FullKey, code string) string
}

var _ NativeSpawner = (*Production)(nil)

type PromptDeps struct {
	Maintenance ports.MaintenancePort
	Attachments PromptAttachments
	Compose     func(text string, replyJSON *string) string
	Spawner     NativeSpawner
	Publish     func(ctx context.Context, bot, messageID string)
}

func (PromptDeps) String() string { return "PromptDeps(<ports>)" }

func (PromptDeps) GoString() string { return "runtime.PromptDeps(<ports>)" }

func (PromptDeps) LogValue() slog.Value { return slog.StringValue("PromptDeps(<ports>)") }

func (d PromptDeps) ready() bool {
	return d.Compose != nil && d.Publish != nil && !nilPort(d.Maintenance) && !nilPort(d.Attachments) && !nilPort(d.Spawner)
}

func nilPort(p any) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	k := v.Kind()
	return (k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice) && v.IsNil()
}

type promptOut struct {
	out ports.PromptOut
	err error
}

var ErrPrompterNotReady = errors.New("api native prompt is missing a dependency")

type Prompter struct {
	n *Native
	d PromptDeps
}

func NewPrompter(n *Native, d PromptDeps) (*Prompter, error) {
	if !n.ready() || !d.ready() {
		return nil, ErrPrompterNotReady
	}
	return &Prompter{n: n, d: d}, nil
}

func (*Prompter) String() string { return "Prompter(<ports>)" }

func (*Prompter) GoString() string { return "runtime.Prompter(<ports>)" }

func (*Prompter) LogValue() slog.Value { return slog.StringValue("Prompter(<ports>)") }

func (p *Prompter) Prompt(ctx context.Context, bot, text, crid string, cacheTTLSecs int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	res := detached(p.n, ctx, promptOut{err: errPromptUnconfirmed}, func(ctx context.Context) promptOut {
		out, err := p.promptBody(ctx, bot, text, crid, cacheTTLSecs, attachments, replyJSON)
		return promptOut{out: out, err: err}
	})
	return res.out, res.err
}

func (p *Prompter) windowOpen(ctx context.Context) bool {
	held, unreadable, err := p.d.Maintenance.WindowHeld(ctx)
	return err == nil && held == nil && unreadable == nil
}

type promptExisting struct {
	turn, delivery, status string
	prompt, run, refused   sql.NullString
}

var errPromptReplay = errors.New("api native prompt replay")

func (p *Prompter) promptBody(ctx context.Context, bot, text, crid string, cacheTTLSecs int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	n, d := p.n, p.d
	rt := n.deps.Runtime
	none := ports.PromptOut{}
	sent := d.Compose(text, replyJSON)
	if cacheTTLSecs != 3600 {
		cacheTTLSecs = 300
	}
	if !rt.Ready() || rt.ShuttingDown() || strings.TrimSpace(text) == "" || strings.TrimSpace(crid) == "" {
		return none, errPromptUnconfirmed
	}
	var resolved []PromptAttachment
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
		resolved = items
	}
	lock, err := n.acquire(ctx, bot)
	if err != nil {
		return none, errPromptUnconfirmed
	}
	defer lock.Unlock()
	if rt.ExplicitRetireQuarantined(bot) {
		return none, errPromptUnconfirmed
	}
	maintenanceOpen := p.windowOpen(ctx)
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
		found, err = scanRow(ctx, q, sqlPromptExisting, []any{conversation, crid}, &ex.turn, &ex.delivery, &ex.prompt, &ex.run, &ex.status, &ex.refused)
		if err != nil {
			return errPromptUnconfirmed
		}
		if found {
			id, err := promptReplayOn(ctx, q, bot, conversation, text, sent, attachments, replyJSON, ex)
			if errors.As(err, &refusal) && refusal.Kind == PromptRefused {
				return refusal
			}
			refusal = nil
			if err != nil {
				return errPromptUnconfirmed
			}
			replay = ports.PromptOut{TurnID: ex.turn, MessageID: id, Delivery: ex.delivery}
			return errPromptReplay
		}
		if !maintenanceOpen {
			refusal = promptRefused(spawnMaintenanceCode)
			return refusal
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
		var busy bool
		if _, err := scanRow(ctx, q, sqlPromptRunBusy, []any{run}, &busy); err != nil {
			return errPromptUnconfirmed
		}
		if busy {
			refusal = promptRefused(spawnBusyCode)
			return refusal
		}
		turn, message = db.NewULID(), db.NewULID()
		res, err := q.ExecContext(ctx, sqlPromptInsertTurn, turn, conversation, run, crid, now, sent, cacheTTLSecs, bot, run, conversation, relayRequestOf(crid))
		if err != nil {
			return errPromptUnconfirmed
		}
		if changed, err := res.RowsAffected(); err != nil || changed != 1 {
			return errPromptUnconfirmed
		}
		if _, err := q.ExecContext(ctx, sqlPromptInsertMsg, message, conversation, turn, text, replyJSON, now); err != nil {
			return errPromptUnconfirmed
		}
		if len(resolved) > 0 && d.Attachments.BindTx(ctx, q, message, resolved) != nil {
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
	key := FullKey{BotID: bot, RunID: run, TurnID: turn}
	refuse := func(code string) error {
		reason := d.Spawner.RefuseNative(ctx, key, code)
		if reason == "" {
			return errPromptUnconfirmed
		}
		d.Publish(ctx, bot, message)
		return promptRefused(reason)
	}
	committed := err == nil
	if committed && n.deps.Hooks.PendingLostAck != nil && n.deps.Hooks.PendingLostAck(crid) {
		committed = false
	}
	if !committed {
		return none, refuse(spawnUndoneCode)
	}
	rt.race("api_native_prompt_after_pending_commit", crid)
	if !p.windowOpen(ctx) || rt.ShuttingDown() || !rt.Ready() {
		return none, refuse(spawnMaintenanceCode)
	}
	if err := d.Spawner.SpawnNative(ctx, key); err != nil {
		return none, refuse(refusalCode(err))
	}
	d.Publish(ctx, bot, message)
	return ports.PromptOut{TurnID: turn, MessageID: message, Delivery: "ok"}, nil
}

func relayRequestOf(crid string) any {
	if id, ok := strings.CutPrefix(crid, "relay-request:"); ok {
		return id
	}
	return nil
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
		if err := r.Scan(db.StrictDests(&u.id, &u.content, &u.source, &u.attachments)...); err != nil {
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
	if !slices.Equal(storedAttachmentIDs(rows[0].attachments), attachments) {
		return "", errPromptUnconfirmed
	}
	if ex.delivery == "failed" && ex.status == "failed" && ex.refused.Valid {
		return "", promptRefused(ex.refused.String)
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
		if err := r.Scan(db.StrictDests(&a.source, &a.incomplete, &a.rewound, &a.conversation)...); err != nil {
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
