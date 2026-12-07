package c4

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/env"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const (
	messagesDefaultLimit = 100
	messagesMaxLimit     = 500
	shareSender          = "share"
	nearDuplicateMax     = 20
	nearDuplicateChars   = 500
	nearDuplicateBytes   = 1000
	sameWordsMinBytes    = 20
)

func init() {
	routes.Register(http.MethodGet, "/api/bots/{id}/messages", http.HandlerFunc(messages))
}

type message struct {
	ID               string
	ConversationID   string
	TurnID           *string
	Role             string
	Content          string
	Source           string
	Incomplete       int64
	TerminalSnapshot *string
	AttachmentsJSON  *string
	RelayFrom        *string
	RelayUnverified  int64
	CreatedAt        string
	UpdatedAt        *string
	RewoundAt        *string
	SentVia          *string
	ReplyQuoteJSON   *string
	KeepWarm         int64
	Seq              int64
}

const messageCols = `id, conversation_id, turn_id, role, content, source, incomplete, terminal_snapshot, attachments_json, relay_from, relay_unverified, created_at, updated_at, rewound_at, sent_via, reply_quote_json, keep_warm, rowid`

func scanMessage(rows *sql.Rows) (message, error) {
	var m message
	err := rows.Scan(&m.ID, &m.ConversationID, &m.TurnID, &m.Role, &m.Content, &m.Source, &m.Incomplete, &m.TerminalSnapshot, &m.AttachmentsJSON, &m.RelayFrom, &m.RelayUnverified, &m.CreatedAt, &m.UpdatedAt, &m.RewoundAt, &m.SentVia, &m.ReplyQuoteJSON, &m.KeepWarm, &m.Seq)
	return m, err
}

type turn struct {
	ID               string  `json:"id"`
	ConversationID   string  `json:"conversation_id"`
	RunID            *string `json:"run_id"`
	Origin           string  `json:"origin"`
	Status           string  `json:"status"`
	Delivery         string  `json:"delivery"`
	ClientRequestID  *string `json:"client_request_id"`
	NativeSessionID  *string `json:"native_session_id"`
	NativeTurnID     *string `json:"native_turn_id"`
	CreatedAt        string  `json:"created_at"`
	CompletedAt      *string `json:"completed_at"`
	DeliveryVerified int64   `json:"delivery_verified"`
	AutoResend       int64   `json:"auto_resend"`
	AwaitsStart      int64   `json:"awaits_start"`
	AwaitsIdle       int64   `json:"awaits_idle"`
	StartError       *string `json:"start_error"`
}

const turnCols = `id, conversation_id, run_id, origin, status, delivery, client_request_id, native_session_id, native_turn_id, created_at, completed_at, delivery_verified, auto_resend, awaits_start, awaits_idle, start_error`

func scanTurn(rows *sql.Rows) (turn, error) {
	var t turn
	err := rows.Scan(&t.ID, &t.ConversationID, &t.RunID, &t.Origin, &t.Status, &t.Delivery, &t.ClientRequestID, &t.NativeSessionID, &t.NativeTurnID, &t.CreatedAt, &t.CompletedAt, &t.DeliveryVerified, &t.AutoResend, &t.AwaitsStart, &t.AwaitsIdle, &t.StartError)
	return t, err
}

type ledgerItem struct {
	ID                string  `json:"id"`
	ProjectID         string  `json:"project_id"`
	CodeNo            int64   `json:"code_no"`
	SourceMessageID   *string `json:"source_message_id"`
	SourceTurnID      *string `json:"source_turn_id"`
	Ordinal           int64   `json:"ordinal"`
	Title             string  `json:"title"`
	Status            string  `json:"status"`
	AccountableRole   string  `json:"accountable_role"`
	OwnerBotID        *string `json:"owner_bot_id"`
	PromisedByBotID   *string `json:"promised_by_bot_id"`
	RelayRequestID    *string `json:"relay_request_id"`
	AssignmentID      *string `json:"assignment_id"`
	Deliverable       string  `json:"deliverable"`
	NextStep          string  `json:"next_step"`
	WaitFor           *string `json:"wait_for"`
	DueAt             *string `json:"due_at"`
	MergedIntoID      *string `json:"merged_into_id"`
	CloseReason       *string `json:"close_reason"`
	DeploySHA         *string `json:"deploy_sha"`
	Version           int64   `json:"version"`
	LastRemindedVer   *int64  `json:"last_reminded_version"`
	LastRemindedStage *string `json:"last_reminded_stage"`
	LastRemindedAt    *string `json:"last_reminded_at"`
	LastRemindedCount int64   `json:"last_reminded_count"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
}

const ledgerCols = `id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, accountable_role, owner_bot_id, promised_by_bot_id, relay_request_id, assignment_id, deliverable, next_step, wait_for, due_at, merged_into_id, close_reason, deploy_sha, version, last_reminded_version, last_reminded_stage, last_reminded_at, last_reminded_count, created_at, updated_at`

func scanLedger(rows *sql.Rows) (ledgerItem, error) {
	var l ledgerItem
	err := rows.Scan(&l.ID, &l.ProjectID, &l.CodeNo, &l.SourceMessageID, &l.SourceTurnID, &l.Ordinal, &l.Title, &l.Status, &l.AccountableRole, &l.OwnerBotID, &l.PromisedByBotID, &l.RelayRequestID, &l.AssignmentID, &l.Deliverable, &l.NextStep, &l.WaitFor, &l.DueAt, &l.MergedIntoID, &l.CloseReason, &l.DeploySHA, &l.Version, &l.LastRemindedVer, &l.LastRemindedStage, &l.LastRemindedAt, &l.LastRemindedCount, &l.CreatedAt, &l.UpdatedAt)
	return l, err
}

type replyQuote struct {
	MessageID string `json:"message_id"`
	Who       string `json:"who"`
	When      string `json:"when"`
	Quote     string `json:"quote"`
}

func parseReplyQuote(raw *string) any {
	if raw == nil {
		return nil
	}
	var q struct {
		MessageID *string `json:"message_id"`
		Who       *string `json:"who"`
		When      *string `json:"when"`
		Quote     *string `json:"quote"`
	}
	if err := json.Unmarshal([]byte(*raw), &q); err != nil || q.MessageID == nil || q.Who == nil || q.When == nil || q.Quote == nil {
		return nil
	}
	return replyQuote{MessageID: *q.MessageID, Who: *q.Who, When: *q.When, Quote: *q.Quote}
}

func messageJSON(m message) map[string]any {
	source := m.Source
	if m.Role == "user" && m.RelayFrom != nil && *m.RelayFrom == shareSender {
		source = "share"
	}
	var attachments any
	if m.AttachmentsJSON != nil {
		attachments = *m.AttachmentsJSON
	}
	return map[string]any{
		"id": m.ID, "conversation_id": m.ConversationID, "turn_id": m.TurnID, "role": m.Role,
		"content": m.Content, "source": source, "incomplete": m.Incomplete,
		"terminal_snapshot": m.TerminalSnapshot, "attachments_json": attachments,
		"relay_from": m.RelayFrom, "relay_unverified": m.RelayUnverified,
		"created_at": m.CreatedAt, "updated_at": m.UpdatedAt, "rewound_at": m.RewoundAt,
		"sent_via": m.SentVia, "keep_warm": m.KeepWarm != 0,
		"reply_quote": parseReplyQuote(m.ReplyQuoteJSON), "seq": m.Seq,
	}
}

func messages(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p.Kind != auth.User {
		forwardMessages(w, r)
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	var botExists int
	if err := d.QueryRowContext(ctx, `SELECT 1 FROM bots WHERE id = ?`, id).Scan(&botExists); err != nil {
		if err == sql.ErrNoRows {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "bot"})
			return
		}
		writeUpstream(w, err)
		return
	}
	conv, err := conversationOf(ctx, d, id)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	if conv == "" {
		forwardMessages(w, r)
		return
	}
	vals := r.URL.Query()
	limit := messagesLimit(vals.Get("limit"))
	before, err := beforeRowid(ctx, d, conv, lastValue(vals, "before"))
	if err != nil {
		if e, ok := err.(cursorError); ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "before message", "reason": e.reason, "message_id": e.messageID})
			return
		}
		writeUpstream(w, err)
		return
	}
	turnFilter := lastValue(vals, "turn_id")
	role := lastValue(vals, "role")
	if role != "" && !slices.Contains([]string{"user", "assistant", "system"}, role) {
		writeBad(w, fmt.Sprintf("bad role `%s`", role))
		return
	}
	msgs, hasMore, err := pageMessages(ctx, d, conv, limit, before, turnFilter, role)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	msgs = pruneDuplicateFallbacks(msgs)
	turns, err := pageTurns(ctx, d, conv, msgs)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	body := map[string]any{"bot_id": id, "conversation_id": conv, "turns": turns, "has_more": hasMore}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageJSON(m))
	}
	if err := stampAll(ctx, d, out); err != nil {
		writeUpstream(w, err)
		return
	}
	body["messages"] = out
	writeJSON(w, http.StatusOK, body)
}

func writeBad(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": msg})
}

func queryRows[T any](ctx context.Context, d *sql.DB, query string, args []any, scan func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func forwardMessages(w http.ResponseWriter, r *http.Request) {
	env.Proxy(w, r)
}

func conversationOf(ctx context.Context, d *sql.DB, botID string) (string, error) {
	var id string
	err := d.QueryRowContext(ctx, `SELECT id FROM conversations WHERE bot_id = ?`, botID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

func messagesLimit(raw string) int64 {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		n = messagesDefaultLimit
	}
	return min(max(n, 1), messagesMaxLimit)
}

func lastValue(vals map[string][]string, key string) string {
	v := vals[key]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

type cursorError struct {
	reason    string
	messageID string
}

func (e cursorError) Error() string {
	return e.reason
}

func beforeRowid(ctx context.Context, d *sql.DB, conv, before string) (*int64, error) {
	if before == "" {
		return nil, nil
	}
	var rowid int64
	var owner string
	err := d.QueryRowContext(ctx, `SELECT rowid, conversation_id FROM messages WHERE id = ?`, before).Scan(&rowid, &owner)
	if err == sql.ErrNoRows {
		return nil, cursorError{reason: "before_message_gone", messageID: before}
	}
	if err != nil {
		return nil, err
	}
	if owner != conv {
		return nil, cursorError{reason: "before_message_not_in_conversation", messageID: before}
	}
	return &rowid, nil
}

func pageMessages(ctx context.Context, d *sql.DB, conv string, limit int64, before *int64, turnFilter, role string) ([]message, bool, error) {
	query := `SELECT ` + messageCols + ` FROM messages WHERE conversation_id = ?`
	args := []any{conv}
	if before != nil {
		query += ` AND rowid < ?`
		args = append(args, *before)
	}
	if turnFilter != "" {
		query += ` AND turn_id = ?`
		args = append(args, turnFilter)
	}
	if role != "" {
		query += ` AND role = ?`
		args = append(args, role)
	}
	query += ` ORDER BY rowid DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := queryRows(ctx, d, query, args, scanMessage)
	if err != nil {
		return nil, false, err
	}
	hasMore := int64(len(rows)) > limit
	if int64(len(rows)) > limit {
		rows = rows[:limit]
	}
	slices.Reverse(rows)
	return rows, hasMore, nil
}

func pageTurns(ctx context.Context, d *sql.DB, conv string, msgs []message) ([]turn, error) {
	seen := map[string]bool{}
	var ids []string
	for _, m := range msgs {
		if m.TurnID != nil && !seen[*m.TurnID] {
			seen[*m.TurnID] = true
			ids = append(ids, *m.TurnID)
		}
	}
	query := `SELECT ` + turnCols + ` FROM turns WHERE conversation_id = ? AND (status IN ('queued','in_flight')`
	args := []any{conv}
	if len(ids) > 0 {
		query += ` OR id IN (` + placeholders(len(ids)) + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	query += `) ORDER BY created_at DESC, rowid DESC`
	return queryRows(ctx, d, query, args, scanTurn)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func pruneDuplicateFallbacks(msgs []message) []message {
	type reply struct{ id, content string }
	var complete []reply
	for _, m := range msgs {
		if m.Role == "assistant" && m.Incomplete == 0 {
			complete = append(complete, reply{m.ID, m.Content})
		}
	}
	if len(complete) == 0 {
		return msgs
	}
	out := make([]message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "assistant" && m.Source == "terminal_fallback" && m.Incomplete != 0 {
			dup := false
			for _, c := range complete {
				if c.id != m.ID && sameOrNearlySameReply(c.content, m.Content) {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

func sameOrNearlySameReply(a, b string) bool {
	at, bt := strings.TrimSpace(a), strings.TrimSpace(b)
	if at == "" || bt == "" {
		return false
	}
	if at == bt {
		return true
	}
	if slices.Equal(strings.Fields(a), strings.Fields(b)) {
		return true
	}
	na, nb := alnumLower(at), alnumLower(bt)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	minLen, maxLen := min(len(na), len(nb)), max(len(na), len(nb))
	if minLen >= sameWordsMinBytes && minLen*10 >= maxLen*6 && (strings.Contains(na, nb) || strings.Contains(nb, na)) {
		return true
	}
	if maxLen <= nearDuplicateBytes {
		return nearlySameReply(a, b)
	}
	return nearlySameReply(firstRunes(a, nearDuplicateChars), firstRunes(b, nearDuplicateChars))
}

func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func alnumLower(s string) string {
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func nearlySameReply(a, b string) bool {
	ra := []rune(alnumLower(a))
	rb := []rune(alnumLower(b))
	longest := max(len(ra), len(rb))
	if longest == 0 {
		return false
	}
	previous := make([]int, len(rb)+1)
	for j := range previous {
		previous[j] = j
	}
	for i, ac := range ra {
		current := make([]int, 0, len(rb)+1)
		current = append(current, i+1)
		for j, bc := range rb {
			substitution := previous[j]
			if ac != bc {
				substitution++
			}
			current = append(current, min(previous[j+1]+1, current[j]+1, substitution))
		}
		previous = current
	}
	return previous[len(rb)]*100 <= longest*nearDuplicateMax
}

func stampAll(ctx context.Context, d *sql.DB, msgs []map[string]any) error {
	ids := map[string]bool{}
	var turnIDs []string
	seenTurn := map[string]bool{}
	for _, m := range msgs {
		from, ok := strOf(m["relay_from"])
		if !ok {
			continue
		}
		if from != "daemon" {
			ids[from] = true
		}
		if t, ok := strOf(m["turn_id"]); ok && !seenTurn[t] {
			seenTurn[t] = true
			turnIDs = append(turnIDs, t)
		}
	}
	names, err := relayNames(ctx, d, sortedKeys(ids))
	if err != nil {
		return err
	}
	clusters, err := clusterByTurn(ctx, d, turnIDs)
	if err != nil {
		return err
	}
	var missing []string
	for _, c := range clusters {
		if _, ok := names[c.assignee]; !ok {
			missing = append(missing, c.assignee)
		}
	}
	more, err := relayNames(ctx, d, missing)
	if err != nil {
		return err
	}
	for k, v := range more {
		names[k] = v
	}
	for _, m := range msgs {
		stampRelayName(m, names)
		stampCluster(m, clusters, names)
	}
	return attachLedger(ctx, d, msgs)
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type relayName struct {
	name    string
	deleted bool
	project string
}

type relayRow struct {
	id      string
	name    string
	deleted bool
	project string
}

func relayNames(ctx context.Context, d *sql.DB, ids []string) (map[string]relayName, error) {
	out := map[string]relayName{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := queryRows(ctx, d, `SELECT id, name, deleted_at IS NOT NULL, project_id FROM bots WHERE id IN (`+placeholders(len(ids))+`)`, args,
		func(rows *sql.Rows) (relayRow, error) {
			var v relayRow
			err := rows.Scan(&v.id, &v.name, &v.deleted, &v.project)
			return v, err
		})
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		out[v.id] = relayName{name: v.name, deleted: v.deleted, project: v.project}
	}
	return out, nil
}

func strOf(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case *string:
		if x != nil {
			return *x, true
		}
	}
	return "", false
}

func stampRelayName(m map[string]any, names map[string]relayName) {
	id, ok := strOf(m["relay_from"])
	if !ok {
		return
	}
	n, ok := names[id]
	if !ok {
		return
	}
	m["relay_from_name"] = n.name
	m["relay_from_deleted"] = n.deleted
	m["relay_from_project_id"] = n.project
}

type clusterRow struct {
	turn     string
	cluster  string
	assignee string
}

type clusterDispatch struct {
	cluster  string
	assignee string
}

func clusterByTurn(ctx context.Context, d *sql.DB, turnIDs []string) (map[string]clusterDispatch, error) {
	out := map[string]clusterDispatch{}
	if len(turnIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(turnIDs))
	for i, id := range turnIDs {
		args[i] = id
	}
	rows, err := queryRows(ctx, d, `SELECT t.id, r.cluster, r.to_bot_id FROM turns t JOIN relay_requests r ON r.id = CASE
           WHEN t.client_request_id LIKE 'relay-request:%' THEN substr(t.client_request_id, 15)
           WHEN t.client_request_id LIKE 'relay-result:%' THEN substr(substr(t.client_request_id, 14), 1, instr(substr(t.client_request_id, 14) || ':', ':') - 1) END
         WHERE r.cluster IS NOT NULL AND t.id IN (`+placeholders(len(turnIDs))+`)`, args,
		func(rows *sql.Rows) (clusterRow, error) {
			var v clusterRow
			err := rows.Scan(&v.turn, &v.cluster, &v.assignee)
			return v, err
		})
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		out[v.turn] = clusterDispatch{cluster: v.cluster, assignee: v.assignee}
	}
	return out, nil
}

func stampCluster(m map[string]any, clusters map[string]clusterDispatch, names map[string]relayName) {
	t, ok := strOf(m["turn_id"])
	if !ok {
		return
	}
	c, ok := clusters[t]
	if _, from := strOf(m["relay_from"]); !ok || !from {
		return
	}
	m["via_cluster"] = c.cluster
	if n, ok := names[c.assignee]; ok {
		m["assignee_name"] = n.name
	}
	m["assignee_bot_id"] = c.assignee
}

func attachLedger(ctx context.Context, d *sql.DB, msgs []map[string]any) error {
	var ids []any
	for _, m := range msgs {
		if id, ok := strOf(m["id"]); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := queryRows(ctx, d, `SELECT `+ledgerCols+` FROM ledger_items WHERE source_message_id IN (`+placeholders(len(ids))+`) ORDER BY ordinal`, ids, scanLedger)
	if err != nil {
		return err
	}
	by := map[string][]map[string]any{}
	for _, l := range rows {
		if l.SourceMessageID == nil {
			continue
		}
		raw, err := json.Marshal(l)
		if err != nil {
			return err
		}
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		v["code"] = fmt.Sprintf("L%d", l.CodeNo)
		by[*l.SourceMessageID] = append(by[*l.SourceMessageID], v)
	}
	for _, m := range msgs {
		id, _ := strOf(m["id"])
		if v, ok := by[id]; ok {
			m["ledger_items"] = v
		}
	}
	return nil
}
