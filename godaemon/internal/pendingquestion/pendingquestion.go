package pendingquestion

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const TailBytes = 512 * 1024

type entry struct {
	IsSidechain json.RawMessage `json:"isSidechain"`
	Type        json.RawMessage `json:"type"`
	Message     json.RawMessage `json:"message"`
}

func str(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func PendingAsk(log string) (map[string]any, bool) {
	_, input, ok := PendingAskEntry(log)
	return input, ok
}

func PendingAskEntry(log string) (string, map[string]any, bool) {
	var id string
	var input json.RawMessage
	pending := false
	for _, line := range strings.Split(log, "\n") {
		var e entry
		if json.Unmarshal([]byte(strings.TrimSuffix(line, "\r")), &e) != nil {
			continue
		}
		if string(e.IsSidechain) == "true" {
			continue
		}
		if t, ok := str(e.Type); ok && t != "assistant" && t != "user" {
			continue
		}
		var msg struct {
			Content []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(e.Message, &msg) != nil || msg.Content == nil {
			continue
		}
		for _, raw := range msg.Content {
			var block map[string]json.RawMessage
			if json.Unmarshal(raw, &block) != nil {
				continue
			}
			kind, _ := str(block["type"])
			switch kind {
			case "tool_use":
				if name, _ := str(block["name"]); name == "AskUserQuestion" {
					id, _ = str(block["id"])
					input, pending = block["input"], true
				}
			case "tool_result":
				if answered, ok := str(block["tool_use_id"]); ok && pending && answered == id {
					pending = false
				}
			}
		}
	}
	if !pending {
		return "", nil, false
	}
	var out map[string]any
	if json.Unmarshal(input, &out) != nil {
		return "", nil, false
	}
	if qs, ok := out["questions"].([]any); !ok || len(qs) == 0 {
		return "", nil, false
	}
	return id, out, true
}

type Deps struct {
	Store   *db.CoreStore
	Files   ports.LocalFS
	Allowed func(ctx context.Context, bot db.Bot, path string) bool
	Remote  func(ctx context.Context, bot db.Bot, run db.Run, host string) (string, bool)
}

func QuestionPending(ctx context.Context, d Deps, bot db.Bot, run db.Run, tool string) bool {
	var host string
	if err := d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return false
	}
	var log string
	var ok bool
	if host == "local" {
		if run.TranscriptPath == nil || !d.Allowed(ctx, bot, *run.TranscriptPath) {
			return false
		}
		log, ok = transcriptread.ReadTail(ctx, d.Files, *run.TranscriptPath, TailBytes)
	} else if d.Remote != nil {
		log, ok = d.Remote(ctx, bot, run, host)
	}
	if !ok {
		return false
	}
	id, _, pending := PendingAskEntry(log)
	return pending && id == tool
}
