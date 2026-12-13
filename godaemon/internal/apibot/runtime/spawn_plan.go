package runtime

import (
	"context"
	"encoding/base64"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const instructionsUpdatedPrefix = "[Instructions updated by AG Man]\n\n"

type Attachment struct {
	MIME  string
	Bytes []byte
}

type TurnPlan struct {
	OpenAI          bool
	Model           string
	SystemText      string
	Prompt          string
	Attachments     []Attachment
	Limits          runner.Limits
	HTTP            runner.HTTPConfig
	Tools           runner.Tools
	MaxCalls        int
	TurnTimeoutSecs uint64
	NewProvider     func() (core.Provider, error)
}

func (p TurnPlan) String() string { return "TurnPlan(<private>)" }

func (p TurnPlan) GoString() string { return "runtime.TurnPlan(<private>)" }

type SpawnPorts interface {
	Plan(ctx context.Context, key FullKey, native bool) (TurnPlan, error)
	VerifyProof(ctx context.Context, proof *Finalized) bool
	SameConversation(ctx context.Context, priorTurn string, key FullKey, native bool) (bool, error)
	ExistingSessionOwner(ctx context.Context, bot string) (run string, exists bool, err error)
	ProveNativeResume(ctx context.Context, bot, run, old string) (SessionCursor, error)
	AdmitNativeDelivery(ctx context.Context, key FullKey) error
	FailPendingTurn(ctx context.Context, key FullKey, err error) error
	Events() runner.Events
	Clock() ports.Clock
	Progress() runner.ProgressSink
}

func alreadyUpdatedWith(messages []core.Message, fresh string) bool {
	expectedPrefix := instructionsUpdatedPrefix + fresh
	expectedWithPrompt := expectedPrefix + "\n\n"
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != "user" {
			continue
		}
		switch content := m.Content.(type) {
		case []any:
			for _, b := range content {
				block, _ := b.(map[string]any)
				if t, _ := block["type"].(string); t != "text" {
					continue
				}
				text, ok := block["text"].(string)
				if !ok {
					continue
				}
				if text == expectedPrefix {
					return true
				}
				if strings.HasPrefix(text, instructionsUpdatedPrefix) {
					return false
				}
			}
		case string:
			if content == expectedPrefix || strings.HasPrefix(content, expectedWithPrompt) {
				return true
			}
			if strings.HasPrefix(content, instructionsUpdatedPrefix) {
				return false
			}
		}
	}
	return false
}

func userContent(plan TurnPlan, needsUpdate bool) any {
	if plan.OpenAI {
		if needsUpdate {
			return instructionsUpdatedPrefix + plan.SystemText + "\n\n" + plan.Prompt
		}
		return plan.Prompt
	}
	if len(plan.Attachments) == 0 && !needsUpdate {
		return plan.Prompt
	}
	blocks := []any{}
	if needsUpdate {
		blocks = append(blocks, map[string]any{"type": "text", "text": instructionsUpdatedPrefix + plan.SystemText})
	}
	for _, a := range plan.Attachments {
		kind := "image"
		if a.MIME == "application/pdf" {
			kind = "document"
		}
		blocks = append(blocks, map[string]any{"type": kind, "source": map[string]any{
			"type": "base64", "media_type": a.MIME, "data": base64.StdEncoding.EncodeToString(a.Bytes),
		}})
	}
	if plan.Prompt != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": plan.Prompt})
	}
	return blocks
}

type timedTools struct {
	inner  runner.Tools
	store  *db.CoreStore
	botID  string
	turnID string
}

func (t timedTools) Execute(ctx context.Context, call core.ToolCall) (string, bool) {
	attemptID := ""
	_ = t.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM api_bot_attempts WHERE bot_id = ? AND turn_id = ? AND state = 'recorded' ORDER BY ordinal DESC, created_at DESC LIMIT 1", t.botID, t.turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&attemptID)...)
		}
		return rows.Err()
	})
	start := time.Now()
	out, ok := t.inner.Execute(ctx, call)
	if attemptID == "" {
		return out, ok
	}
	entry := timingEntry(call.Name, uint64(time.Since(start).Milliseconds()), !ok)
	store := t.store
	go func() {
		defer gosafe.Recover("runtime.timedTools.Execute")
		_ = store.Write(context.Background(), func(q db.CoreConn) error {
			_, err := q.ExecContext(context.Background(),
				"UPDATE api_bot_attempts SET usage_json = json_set(usage_json, '$.tools', json_insert(COALESCE(json_extract(usage_json, '$.tools'), '[]'), '$[#]', json(?))) WHERE id = ? AND usage_json IS NOT NULL AND json_valid(usage_json) AND json_type(usage_json) = 'object'",
				entry, attemptID)
			return err
		})
	}()
	return out, ok
}

func CloseTools(t runner.Tools) {
	if c, ok := t.(io.Closer); ok && c != nil {
		_ = c.Close()
	}
}

func (t timedTools) String() string { return "timedTools(<private>)" }

func timingEntry(name string, durationMS uint64, isError bool) string {
	raw, err := serdejson.MarshalSortedString(map[string]any{"name": name, "duration_ms": durationMS, "is_error": isError})
	if err != nil {
		return "{}"
	}
	return raw
}

func itoa64(v uint64) string { return strconv.FormatUint(v, 10) }

func trimmedNonEmpty(s string) bool { return strings.TrimSpace(s) != "" }
