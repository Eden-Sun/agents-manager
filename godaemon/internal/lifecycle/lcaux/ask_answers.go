package lcaux

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	AskIDPrefix    = "ask:"
	AskContentType = "ask_answers"
	AskCarriedKey  = "agm_asks"
	askTailBytes   = 512 * 1024
	askMaxRecords  = 20
)

type AskItem struct {
	Header   *string `json:"header,omitempty"`
	Question string  `json:"question"`
	Answer   *string `json:"answer"`
	Notes    *string `json:"notes,omitempty"`
}

type AskRecord struct {
	ID    string    `json:"id"`
	At    *string   `json:"at,omitempty"`
	Items []AskItem `json:"items"`
}

func (r AskRecord) Answered() bool {
	for _, it := range r.Items {
		if it.Answer != nil {
			return true
		}
	}
	return false
}

func (r AskRecord) Content() string {
	items := r.Items
	if items == nil {
		items = []AskItem{}
	}
	payload := map[string]any{
		"type":        AskContentType,
		"tool_use_id": r.ID,
		"answered":    r.Answered(),
		"items":       items,
	}
	out, err := serdejson.MarshalSortedString(payload)
	if err != nil {
		return "{}"
	}
	return out
}

func answerText(v any) *string {
	switch x := v.(type) {
	case string:
		s := x
		return &s
	case []any:
		parts := make([]string, 0, len(x))
		for _, elem := range x {
			if s, ok := elem.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		joined := strings.Join(parts, "、")
		return &joined
	default:
		return nil
	}
}

func askItems(questions any, answers map[string]any, annotations map[string]any) []AskItem {
	qArr, ok := questions.([]any)
	if !ok {
		return nil
	}
	out := make([]AskItem, 0, len(qArr))
	for _, rawQ := range qArr {
		qm, ok := rawQ.(map[string]any)
		if !ok {
			continue
		}
		question, ok := qm["question"].(string)
		if !ok {
			continue
		}
		var ans *string
		if answers != nil {
			if av, exists := answers[question]; exists {
				ans = answerText(av)
			}
		}
		var notes *string
		if annotations != nil {
			if annObj, ok := annotations[question].(map[string]any); ok {
				if rawNotes, ok := annObj["notes"].(string); ok {
					trimmed := strings.TrimSpace(rawNotes)
					if trimmed != "" {
						notes = &trimmed
					}
				}
			}
		}
		var header *string
		if h, ok := qm["header"].(string); ok {
			hs := h
			header = &hs
		}
		out = append(out, AskItem{
			Header:   header,
			Question: question,
			Answer:   ans,
			Notes:    notes,
		})
	}
	return out
}

func isCancellation(entry map[string]any, block map[string]any) bool {
	if s, ok := entry["toolUseResult"].(string); ok && strings.Contains(strings.ToLower(s), "reject") {
		return true
	}
	var text string
	switch c := block["content"].(type) {
	case string:
		text = c
	case []any:
		parts := make([]string, 0, len(c))
		for _, p := range c {
			if pm, ok := p.(map[string]any); ok {
				if t, ok := pm["text"].(string); ok {
					parts = append(parts, t)
				}
			}
		}
		text = strings.Join(parts, "\n")
	}
	return strings.HasPrefix(text, "The user did not answer") || strings.HasPrefix(text, "The user doesn't want to proceed")
}

func splitRustLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{""}
	}
	raw := strings.Split(s, "\n")
	for i := range raw {
		raw[i] = strings.TrimSuffix(raw[i], "\r")
	}
	return raw
}

func AsksFromTranscript(log string) []AskRecord {
	asked := map[string]map[string]any{}
	var out []AskRecord
	for _, line := range splitRustLines(log) {
		var entry map[string]any
		if err := serdejson.UnmarshalString(line, &entry); err != nil {
			continue
		}
		if typ, ok := entry["type"].(string); ok && typ != "assistant" && typ != "user" {
			continue
		}
		msg, ok := entry["message"].(map[string]any)
		if !ok {
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, rawBlock := range content {
			block, ok := rawBlock.(map[string]any)
			if !ok {
				continue
			}
			btype, _ := block["type"].(string)
			switch btype {
			case "tool_use":
				name, _ := block["name"].(string)
				if name != "AskUserQuestion" {
					continue
				}
				id, okID := block["id"].(string)
				input, okIn := block["input"].(map[string]any)
				if okID && okIn {
					asked[id] = input
				}
			case "tool_result":
				id, okID := block["tool_use_id"].(string)
				if !okID {
					continue
				}
				input, exists := asked[id]
				if !exists {
					continue
				}
				resultObj, _ := entry["toolUseResult"].(map[string]any)
				var fromResult map[string]any
				if resultObj != nil {
					if a, ok := resultObj["answers"].(map[string]any); ok {
						fromResult = a
					}
				}
				var recItems []AskItem
				if fromResult != nil {
					var questions any
					if rq, ok := resultObj["questions"].([]any); ok {
						questions = rq
					} else {
						questions = input["questions"]
					}
					anns, _ := resultObj["annotations"].(map[string]any)
					recItems = askItems(questions, fromResult, anns)
				} else if isCancellation(entry, block) {
					recItems = askItems(input["questions"], nil, nil)
				} else {
					continue
				}
				if len(recItems) == 0 {
					continue
				}
				var at *string
				if ts, ok := entry["timestamp"].(string); ok {
					s := ts
					at = &s
				}
				out = append(out, AskRecord{ID: id, At: at, Items: recItems})
			}
		}
	}
	return out
}

func AskFromPostToolUse(payload map[string]any) *AskRecord {
	if name, _ := payload["tool_name"].(string); name != "AskUserQuestion" {
		return nil
	}
	id, ok := payload["tool_use_id"].(string)
	if !ok {
		return nil
	}
	input, ok := payload["tool_input"].(map[string]any)
	if !ok {
		return nil
	}
	response, ok := payload["tool_response"].(map[string]any)
	if !ok {
		return nil
	}
	answers, ok := response["answers"].(map[string]any)
	if !ok {
		return nil
	}
	questions, ok := input["questions"]
	if !ok {
		return nil
	}
	anns, _ := response["annotations"].(map[string]any)
	it := askItems(questions, answers, anns)
	rec := AskRecord{ID: id, At: nil, Items: it}
	if !rec.Answered() {
		return nil
	}
	return &rec
}

func AskCarried(payload map[string]any) []AskRecord {
	arr, ok := payload[AskCarriedKey].([]any)
	if !ok {
		return nil
	}
	limit := len(arr)
	if limit > askMaxRecords {
		limit = askMaxRecords
	}
	var out []AskRecord
	for i := 0; i < limit; i++ {
		raw, err := serdejson.Marshal(arr[i])
		if err != nil {
			continue
		}
		var rec AskRecord
		if err := serdejson.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if rec.ID == "" || len(rec.Items) == 0 {
			continue
		}
		out = append(out, rec)
	}
	return out
}

func trimUTF8Tail(b []byte, max int) string {
	if len(b) > max {
		b = b[len(b)-max:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return string(b)
}

func AskFromLocalTranscript(ctx context.Context, fs ports.LocalFS, path string) []AskRecord {
	if fs == nil || path == "" {
		return nil
	}
	raw, err := fs.ReadFile(ctx, path, 0)
	if err != nil {
		return nil
	}
	recs := AsksFromTranscript(trimUTF8Tail(raw, askTailBytes))
	if len(recs) > askMaxRecords {
		recs = recs[len(recs)-askMaxRecords:]
	}
	return recs
}

func normalizeAskTimestamp(at string) (string, bool) {
	t, ok := rstime.ParseRFC3339(at)
	if !ok {
		return "", false
	}
	return t.ISOMillis(), true
}

func nowMillisRFC3339(clock ports.Clock) string {
	return clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func recordAskOnTurn(
	ctx context.Context,
	store *db.CoreStore,
	sink ports.EventSink,
	clock ports.Clock,
	botID, conversationID, turnID, turnStarted string,
	records []AskRecord,
) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	var floor *int64
	if ts, ok := rstime.ParseRFC3339(turnStarted); ok {
		sec, _ := ts.Split()
		f := sec - 2
		floor = &f
	}
	added := 0
	for _, rec := range records {
		var atStr string
		hasAt := false
		if rec.At != nil {
			if norm, ok := normalizeAskTimestamp(*rec.At); ok {
				atStr = norm
				hasAt = true
			}
		}
		if floor != nil && hasAt {
			if parsed, ok := rstime.ParseRFC3339(atStr); ok {
				sec, _ := parsed.Split()
				if sec < *floor {
					continue
				}
			}
		}
		createdAt := atStr
		if !hasAt {
			createdAt = nowMillisRFC3339(clock)
		}
		id := AskIDPrefix + conversationID + ":" + rec.ID
		var inserted bool
		var msg db.Message
		err := store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(
				ctx,
				`INSERT OR IGNORE INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at)
				 VALUES (?,?,?,'system',?,'system',0,?)`,
				id, conversationID, turnID, rec.Content(), createdAt,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil || n == 0 {
				return err
			}
			inserted = true
			fetched, err := db.Fetch[db.Message](ctx, q, id)
			if err != nil {
				return err
			}
			if fetched != nil {
				msg = *fetched
			}
			return nil
		})
		if err != nil {
			return added, err
		}
		if !inserted {
			continue
		}
		added++
		if sink != nil {
			payload, err := serdejson.MarshalSortedString(map[string]any{
				"bot_id":  botID,
				"message": messageToJSONMap(msg),
			})
			if err == nil {
				bid := botID
				_, _ = sink.Emit(ctx, ports.EventEnvelope{
					Kind:        "message_added",
					BotID:       &bid,
					PayloadJSON: payload,
				})
			}
		}
	}
	return added, nil
}

func messageToJSONMap(m db.Message) map[string]any {
	return map[string]any{
		"seq":               m.Seq,
		"id":                m.ID,
		"conversation_id":   m.ConversationID,
		"turn_id":           m.TurnID,
		"role":              m.Role,
		"content":           m.Content,
		"source":            m.Source,
		"incomplete":        m.Incomplete,
		"terminal_snapshot": m.TerminalSnapshot,
		"group_id":          m.GroupID,
		"attachments_json":  m.AttachmentsJSON,
		"relay_from":        m.RelayFrom,
		"created_at":        m.CreatedAt,
		"updated_at":        m.UpdatedAt,
		"rewound_at":        m.RewoundAt,
		"relay_unverified":  m.RelayUnverified,
		"relay_turn_id":     m.RelayTurnID,
		"sent_via":          m.SentVia,
		"keep_warm":         m.KeepWarm,
		"reply_quote_json":  m.ReplyQuoteJSON,
		"relay_auth":        m.RelayAuth,
	}
}

func RecordAskForTurn(
	ctx context.Context,
	store *db.CoreStore,
	sink ports.EventSink,
	clock ports.Clock,
	botID, conversationID string,
	runID *string,
	turnID string,
	records []AskRecord,
) (int, error) {
	var turnStarted string
	var found bool
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(
			ctx,
			`SELECT created_at FROM turns WHERE id = ? AND conversation_id = ? AND run_id IS ? AND status <> 'queued'`,
			turnID, conversationID, runID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(&turnStarted)
	})
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	return recordAskOnTurn(ctx, store, sink, clock, botID, conversationID, turnID, turnStarted, records)
}

func RecordAskInFlight(
	ctx context.Context,
	store *db.CoreStore,
	sink ports.EventSink,
	clock ports.Clock,
	botID, conversationID string,
	records []AskRecord,
) (int, error) {
	var turnID, turnStarted string
	var found bool
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(
			ctx,
			`SELECT id, created_at FROM turns WHERE conversation_id = ? AND status = 'in_flight' ORDER BY created_at DESC, rowid DESC LIMIT 1`,
			conversationID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(&turnID, &turnStarted)
	})
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	return recordAskOnTurn(ctx, store, sink, clock, botID, conversationID, turnID, turnStarted, records)
}
