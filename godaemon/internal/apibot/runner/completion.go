package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
)

const completionSource = "transcript"

const expiresAtTS = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', s.expires_at), s.expires_at)"

type StoreError string

const (
	ErrRetryable StoreError = "retryable"
	ErrAmbiguous StoreError = "ambiguous"
)

func (e StoreError) Error() string { return string(e) }

type TurnKey struct {
	BotID  string
	RunID  string
	TurnID string
}

func (k TurnKey) String() string { return "TurnKey(<ids>)" }

func (k TurnKey) GoString() string { return "runner.TurnKey(<ids>)" }

func (k TurnKey) LogValue() slog.Value { return slog.StringValue("TurnKey(<ids>)") }

type Events interface {
	EmitMessageAdded(ctx context.Context, bot string, m db.Message)
	EmitTurn(ctx context.Context, turnID string)
	BotStatusChanged(ctx context.Context, bot string) error
}

type Committed struct {
	Message         *db.Message
	SessionRevision int64
}

func (c Committed) String() string { return "Committed(<private>)" }

func (c Committed) GoString() string { return "runner.Committed(<private>)" }

func (c Committed) LogValue() slog.Value { return slog.StringValue("Committed(<private>)") }

type Outcome struct {
	Committed *Committed
	Fenced    bool
}

func (o Outcome) String() string { return "Outcome(<private>)" }

func (o Outcome) GoString() string { return "runner.Outcome(<private>)" }

func (o Outcome) LogValue() slog.Value { return slog.StringValue("Outcome(<private>)") }

type ProbeKind int

const (
	ProbeApplied ProbeKind = iota + 1
	ProbePending
	ProbeStale
	ProbeUnconfirmed
)

type Probe struct {
	Kind      ProbeKind
	Committed *Committed
	Stale     *core.Pending
}

func (p Probe) String() string { return "Probe(<private>)" }

func (p Probe) GoString() string { return "runner.Probe(<private>)" }

func (p Probe) LogValue() slog.Value { return slog.StringValue("Probe(<private>)") }

func sameTurn(key TurnKey, id core.AdapterIdentity) bool {
	return key.BotID == id.BotID && key.RunID == id.RunID && key.TurnID == id.TurnID
}

func scalarBool(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return false, err
		}
	}
	return n != 0, rows.Err()
}

func scalarInt(ctx context.Context, q db.CoreConn, query string, args ...any) (int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return 0, err
		}
	}
	return n, rows.Err()
}

func scalarString(ctx context.Context, q db.CoreConn, query string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var s *string
	if err := rows.Scan(db.StrictDests(&s)...); err != nil {
		return nil, err
	}
	return s, rows.Err()
}

const ownerIsCurrentSQL = "SELECT EXISTS(" +
	"SELECT 1 FROM bots b JOIN runs r ON r.bot_id=b.id " +
	"JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=b.id " +
	"JOIN api_bot_sessions s ON s.bot_id=b.id AND s.owner_run_id=r.id AND s.owner_turn_id=t.id " +
	"WHERE b.id=? AND r.id=? AND t.id=? AND s.id=? AND s.generation=? " +
	"AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND r.state='running' " +
	"AND t.status IN ('in_flight','completed','failed') AND t.delivery='ok' " +
	"AND s.retired_at IS NULL AND " + expiresAtTS + ">? " +
	"AND NOT EXISTS(SELECT 1 FROM runs successor WHERE successor.bot_id=b.id AND successor.id!=r.id AND successor.state IN ('starting','running','stopping')))"

func CompletionOwnerIsCurrent(ctx context.Context, store *db.CoreStore, key TurnKey, id core.AdapterIdentity) (bool, error) {
	if !sameTurn(key, id) {
		return false, nil
	}
	var current bool
	err := store.Read(func(q db.CoreConn) error {
		var err error
		current, err = scalarBool(ctx, q, ownerIsCurrentSQL, key.BotID, key.RunID, key.TurnID, id.SessionID, id.Generation, db.Now())
		return err
	})
	if err != nil {
		return false, ErrRetryable
	}
	return current, nil
}

func EmitAfterCommit(ctx context.Context, events Events, key TurnKey, c Committed) {
	if c.Message != nil {
		events.EmitMessageAdded(ctx, key.BotID, *c.Message)
	}
	events.EmitTurn(ctx, key.TurnID)
}

const conversationOfOwnerSQL = "SELECT c.id FROM bots b JOIN runs r ON r.bot_id=b.id JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id " +
	"WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND r.id=? AND r.state='running' " +
	"AND t.id=? AND t.run_id=r.id AND t.status='in_flight' AND c.bot_id=b.id"

func sessionRevisionOn(ctx context.Context, q db.CoreConn, id core.AdapterIdentity) (int64, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT revision FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND retired_at IS NULL",
		id.SessionID, id.BotID, id.RunID, id.TurnID, id.Generation)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, errors.New("API-bot completion has no exact session cursor")
	}
	var rev int64
	if err := rows.Scan(db.StrictDests(&rev)...); err != nil {
		return 0, err
	}
	return rev, rows.Err()
}

func storeInTransaction(ctx context.Context, q db.CoreConn, key TurnKey, id core.AdapterIdentity, text string) (*Committed, error) {
	conv, err := scalarString(ctx, q, conversationOfOwnerSQL, key.BotID, key.RunID, key.TurnID)
	if err != nil {
		return nil, err
	}
	if conv == nil {
		return nil, nil
	}
	if _, err := db.CloseReservedUnknownOn(ctx, q, key.BotID, key.RunID, key.TurnID, db.Now()); err != nil {
		return nil, err
	}
	outcome, err := turnctl.CompleteAPIBotOn(ctx, q, key.BotID, key.RunID, key.TurnID)
	if err != nil {
		return nil, err
	}
	if outcome.Kind != turnctl.Applied {
		return nil, nil
	}
	turn := key.TurnID
	msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: *conv, TurnID: &turn, Role: "assistant", Content: text, Source: completionSource})
	if err != nil {
		return nil, err
	}
	rev, err := sessionRevisionOn(ctx, q, id)
	if err != nil {
		return nil, err
	}
	return &Committed{Message: &msg, SessionRevision: rev}, nil
}

func failInTransaction(ctx context.Context, q db.CoreConn, key TurnKey, id core.AdapterIdentity) (*Committed, error) {
	if _, err := db.CloseReservedUnknownOn(ctx, q, key.BotID, key.RunID, key.TurnID, db.Now()); err != nil {
		return nil, err
	}
	outcome, err := turnctl.FailAPIBotOn(ctx, q, key.BotID, key.RunID, key.TurnID)
	if err != nil {
		return nil, err
	}
	if outcome.Kind != turnctl.Applied {
		return nil, nil
	}
	rev, err := sessionRevisionOn(ctx, q, id)
	if err != nil {
		return nil, err
	}
	return &Committed{SessionRevision: rev}, nil
}

func exactRevision(ctx context.Context, store *db.CoreStore, id core.AdapterIdentity) (int64, bool, error) {
	var rev int64
	var found bool
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx,
			"SELECT revision FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND retired_at IS NULL",
			id.SessionID, id.BotID, id.RunID, id.TurnID, id.Generation)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(db.StrictDests(&rev)...)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, false, ErrRetryable
	}
	return rev, found, nil
}

func StoreDurableAfterJoin(ctx context.Context, store *db.CoreStore, key TurnKey, id core.AdapterIdentity, payload core.Payload) (Outcome, error) {
	if !sameTurn(key, id) {
		return Outcome{Fenced: true}, nil
	}
	stored, err := core.Load(ctx, store, id)
	if err != nil {
		return Outcome{}, ErrRetryable
	}
	var item core.Pending
	if stored != nil {
		if !stored.Item.Payload.Equal(payload) {
			return Outcome{}, ErrAmbiguous
		}
		switch stored.State {
		case core.ReceiptFenced:
			return Outcome{Fenced: true}, nil
		case core.ReceiptApplied:
			probe, err := ProbeAfterJoin(ctx, store, id, payload)
			if err != nil {
				return Outcome{}, err
			}
			if probe.Kind == ProbeApplied {
				return Outcome{Committed: probe.Committed}, nil
			}
			return Outcome{}, ErrAmbiguous
		case core.ReceiptPending:
			item = stored.Item
		default:
			item = stored.Item
		}
	} else {
		rev, found, err := exactRevision(ctx, store, id)
		if err != nil {
			return Outcome{}, err
		}
		if !found {
			return Outcome{}, ErrRetryable
		}
		item = core.Pending{Identity: id, Revision: rev, Payload: payload}
		saved, err := core.Save(ctx, store, id, rev, payload)
		if err != nil {
			return Outcome{}, ErrAmbiguous
		}
		if saved == core.SavedFenced {
			return Outcome{Fenced: true}, nil
		}
	}
	return ConsumeReceipt(ctx, store, key, item)
}

var (
	errRollbackAmbiguous = errors.New("rolled back, outcome ambiguous")
	errRollbackFenced    = errors.New("rolled back, fenced")
	errRollbackRetry     = errors.New("rolled back")
)

func ConsumeReceipt(ctx context.Context, store *db.CoreStore, key TurnKey, item core.Pending) (Outcome, error) {
	if !sameTurn(key, item.Identity) {
		return Outcome{Fenced: true}, nil
	}
	var committed *Committed
	ran := false
	var fnErr error
	err := store.Write(ctx, func(q db.CoreConn) error {
		ran = true
		fnErr = consumeInTx(ctx, q, key, item, &committed)
		return fnErr
	})
	switch {
	case err == nil:
		return Outcome{Committed: committed}, nil
	case errors.Is(err, errRollbackFenced):
		if core.FenceStale(ctx, store, item) != nil {
			return Outcome{}, ErrRetryable
		}
		return Outcome{Fenced: true}, nil
	case errors.Is(err, errRollbackAmbiguous):
		return Outcome{}, ErrAmbiguous
	case !ran || fnErr != nil:
		return Outcome{}, ErrRetryable
	default:
		return Outcome{}, ErrAmbiguous
	}
}

func consumeInTx(ctx context.Context, q db.CoreConn, key TurnKey, item core.Pending, out **Committed) error {
	matches, err := core.MatchesOn(ctx, q, item, core.ReceiptPending)
	if err != nil {
		return errRollbackRetry
	}
	if !matches {
		return errRollbackAmbiguous
	}
	live, err := core.OwnerOn(ctx, q, item.Identity, item.Revision, "in_flight")
	if err != nil {
		return errRollbackRetry
	}
	if !live {
		return errRollbackFenced
	}
	count, err := assistantCount(ctx, q, key.TurnID)
	if err != nil {
		return errRollbackRetry
	}
	if count != 0 {
		return errRollbackAmbiguous
	}
	var committed *Committed
	if item.Payload.Outcome() == core.JoinCompleted {
		text, ok := item.Payload.Text()
		if !ok {
			return errRollbackRetry
		}
		committed, err = storeInTransaction(ctx, q, key, item.Identity, text)
	} else {
		committed, err = failInTransaction(ctx, q, key, item.Identity)
	}
	if err != nil || committed == nil {
		return errRollbackRetry
	}
	marked, err := core.MarkOn(ctx, q, item, core.DispositionApplied)
	if err != nil || !marked {
		return errRollbackRetry
	}
	*out = committed
	return nil
}

func assistantCount(ctx context.Context, q db.CoreConn, turn string) (int64, error) {
	return scalarInt(ctx, q, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant'", turn)
}

func ProbeAfterJoin(ctx context.Context, store *db.CoreStore, id core.AdapterIdentity, payload core.Payload) (Probe, error) {
	stored, err := core.Load(ctx, store, id)
	if err != nil {
		return Probe{}, ErrRetryable
	}
	var probe Probe
	err = store.ReadSnapshot(ctx, func(q db.CoreConn) error {
		var err error
		probe, err = probeInTx(ctx, q, id, payload, stored)
		return err
	})
	if err != nil {
		return Probe{}, ErrRetryable
	}
	return probe, nil
}

func probeInTx(ctx context.Context, q db.CoreConn, id core.AdapterIdentity, payload core.Payload, stored *core.Stored) (Probe, error) {
	unconfirmed := Probe{Kind: ProbeUnconfirmed}
	if stored == nil {
		rows, err := q.QueryContext(ctx,
			"SELECT revision FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND retired_at IS NULL",
			id.SessionID, id.BotID, id.RunID, id.TurnID, id.Generation)
		if err != nil {
			return Probe{}, err
		}
		var rev int64
		found := rows.Next()
		if found {
			err = rows.Scan(db.StrictDests(&rev)...)
		} else {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return Probe{}, err
		}
		if !found {
			return unconfirmed, nil
		}
		absent, err := scalarBool(ctx, q, "SELECT NOT EXISTS(SELECT 1 FROM api_bot_join_receipts WHERE session_id=? AND turn_id=?)", id.SessionID, id.TurnID)
		if err != nil {
			return Probe{}, err
		}
		count, err := assistantCount(ctx, q, id.TurnID)
		if err != nil {
			return Probe{}, err
		}
		live := false
		if absent && count == 0 {
			if live, err = core.OwnerOn(ctx, q, id, rev, "in_flight"); err != nil {
				return Probe{}, err
			}
		}
		if absent && count == 0 && live {
			return Probe{Kind: ProbePending}, nil
		}
		return unconfirmed, nil
	}
	item := stored.Item
	if !item.Payload.Equal(payload) {
		return unconfirmed, nil
	}
	switch stored.State {
	case core.ReceiptFenced:
		return Probe{Kind: ProbeStale, Stale: &item}, nil
	case core.ReceiptPending:
		ok, err := core.MatchesOn(ctx, q, item, core.ReceiptPending)
		if err != nil {
			return Probe{}, err
		}
		if !ok {
			return unconfirmed, nil
		}
		live, err := core.OwnerOn(ctx, q, id, item.Revision, "in_flight")
		if err != nil {
			return Probe{}, err
		}
		if !live {
			return Probe{Kind: ProbeStale, Stale: &item}, nil
		}
		count, err := assistantCount(ctx, q, id.TurnID)
		if err != nil {
			return Probe{}, err
		}
		if count == 0 {
			return Probe{Kind: ProbePending}, nil
		}
		return unconfirmed, nil
	case core.ReceiptApplied:
		status := "failed"
		if payload.Outcome() == core.JoinCompleted {
			status = "completed"
		}
		matches, err := core.MatchesOn(ctx, q, item, core.ReceiptApplied)
		if err != nil {
			return Probe{}, err
		}
		if !matches {
			return unconfirmed, nil
		}
		live, err := core.OwnerOn(ctx, q, id, item.Revision, status)
		if err != nil {
			return Probe{}, err
		}
		if !live {
			return unconfirmed, nil
		}
		count, err := assistantCount(ctx, q, id.TurnID)
		if err != nil {
			return Probe{}, err
		}
		var message *db.Message
		if payload.Outcome() == core.JoinCompleted {
			if count != 1 {
				return unconfirmed, nil
			}
			text, _ := payload.Text()
			message, err = findAssistantMessage(ctx, q, id, text)
			if err != nil {
				return Probe{}, err
			}
			if message == nil {
				return unconfirmed, nil
			}
		} else if count != 0 {
			return unconfirmed, nil
		}
		return Probe{Kind: ProbeApplied, Committed: &Committed{Message: message, SessionRevision: item.Revision}}, nil
	}
	return unconfirmed, nil
}

func findAssistantMessage(ctx context.Context, q db.CoreConn, id core.AdapterIdentity, text string) (*db.Message, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT m.id FROM messages m JOIN turns t ON t.id=m.turn_id JOIN conversations c ON c.id=t.conversation_id WHERE t.id=? AND m.conversation_id=c.id AND c.bot_id=? AND m.role='assistant' AND m.source='transcript' AND m.incomplete=0 AND m.rewound_at IS NULL AND m.content=?",
		id.TurnID, id.BotID, text)
	if err != nil {
		return nil, err
	}
	var msgID string
	found := rows.Next()
	if found {
		err = rows.Scan(db.StrictDests(&msgID)...)
	} else {
		err = rows.Err()
	}
	rows.Close()
	if err != nil || !found {
		return nil, err
	}
	return db.Fetch[db.Message](ctx, q, msgID)
}

func postSystemNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, text, label string) {
	var posted *db.Message
	err := store.Write(ctx, func(q db.CoreConn) error {
		conv, err := scalarString(ctx, q, "SELECT conversation_id FROM turns WHERE id=? AND run_id=?", key.TurnID, key.RunID)
		if err != nil || conv == nil {
			return err
		}
		turn := key.TurnID
		msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: *conv, TurnID: &turn, Role: "system", Content: text, Source: "system"})
		if err != nil {
			return err
		}
		posted = &msg
		return nil
	})
	switch {
	case err != nil:
		slog.Warn("API bot "+label+" could not be stored", "bot", key.BotID, "turn", key.TurnID)
	case posted != nil:
		events.EmitMessageAdded(ctx, key.BotID, *posted)
	}
}

func FailureNoticeText(reason string) string {
	if rest, ok := strings.CutPrefix(reason, "api_total_cap_reached:cap="); ok {
		if capText, spent, found := strings.Cut(rest, ":spent="); found {
			return fmt.Sprintf("⚠ 這一回合失敗（api_total_cap_reached）：已達總花費上限 $%s（已花 $%s）", capText, spent)
		}
		return "⚠ 這一回合失敗（api_total_cap_reached）：" + core.FailureExplanation(reason)
	}
	if rest, ok := strings.CutPrefix(reason, "api_http_"); ok {
		status, _, _ := strings.Cut(rest, ":")
		return "⚠ 這一回合失敗（api_http_" + status + "）：" + core.FailureExplanation(reason)
	}
	if strings.HasPrefix(reason, "api_invalid_response:") {
		return "⚠ 這一回合失敗（api_invalid_response）：" + core.FailureExplanation(reason)
	}
	return "⚠ 這一回合失敗（" + reason + "）：" + core.FailureExplanation(reason)
}

func PostFailureNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, reason string) {
	slog.Warn("API bot turn failed", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "reason", reason)
	postSystemNotice(ctx, store, events, key, FailureNoticeText(reason), "failure notice")
}

func PostCapNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, maxCalls int) {
	text := fmt.Sprintf("已達本回合 API 呼叫上限（%d 次），回覆 continue 可接著做。", maxCalls)
	postSystemNotice(ctx, store, events, key, text, "cap notice")
}

func PostTimeLimitNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, secs uint64) {
	text := fmt.Sprintf("已達本回合時間上限（%d 秒），模型已停止動作並寫出摘要；回覆 continue 可接著做。時間上限可在 claude-api 設定調整。", secs)
	postSystemNotice(ctx, store, events, key, text, "time limit notice")
}

func PostCompactionNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, text string) {
	postSystemNotice(ctx, store, events, key, text, "compaction notice")
}

func PostModelSwitchNotice(ctx context.Context, store *db.CoreStore, events Events, key TurnKey, text string) {
	postSystemNotice(ctx, store, events, key, text, "model switch notice")
}

func SetRunAgentStatus(ctx context.Context, store *db.CoreStore, events Events, botID, runID, status string) {
	var changed int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND state IN ('starting','running') AND agent_status!=?", status, runID, botID, status)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	})
	if err != nil {
		changed = 0
	}
	if changed > 0 {
		_ = events.BotStatusChanged(ctx, botID)
	}
}

func iterationContextTokens(it any) (uint64, bool) {
	obj, ok := it.(map[string]any)
	if !ok {
		return 0, false
	}
	var sum uint64
	any_ := false
	for _, k := range []string{"input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		if n, ok := uintField(obj, k); ok {
			sum += n
			any_ = true
		}
	}
	return sum, any_
}

func CompactionNote(usage any, hasCompactionBlock bool) (string, bool) {
	var iterations []any
	if obj, ok := usage.(map[string]any); ok {
		iterations, _ = obj["iterations"].([]any)
	}
	find := func(kind string) any {
		for _, it := range iterations {
			if obj, ok := it.(map[string]any); ok && obj["type"] == kind {
				return it
			}
		}
		return nil
	}
	comp := find("compaction")
	if !hasCompactionBlock && comp == nil {
		return "", false
	}
	var before, after uint64
	var haveBefore, haveAfter bool
	if comp != nil {
		before, haveBefore = iterationContextTokens(comp)
	}
	if msg := find("message"); msg != nil {
		after, haveAfter = iterationContextTokens(msg)
	}
	if haveBefore && haveAfter && before > 0 && after > 0 {
		return fmt.Sprintf("對話已由 API 壓縮（約 %d tokens → %d tokens）", before, after), true
	}
	return "對話已由 API 壓縮", true
}

func StoredRevision(ctx context.Context, store *db.CoreStore, id core.AdapterIdentity) (int64, bool, error) {
	return exactRevision(ctx, store, id)
}
