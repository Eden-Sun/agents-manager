package pendingquestion

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	TailBytes         = 512 * 1024
	RemoteReadTimeout = 5 * time.Second
)

func PendingAsk(log string) (any, bool) {
	_, input, ok := PendingAskEntry(log)
	return input, ok
}

func PendingAskEntry(log string) (string, any, bool) {
	var pendingID string
	var pendingInput any
	pending := false
	for _, line := range lines(log) {
		v, err := serdejson.DecodeAny(line)
		if err != nil {
			continue
		}
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if side, ok := entry["isSidechain"].(bool); ok && side {
			continue
		}
		if t, ok := entry["type"].(string); ok && t != "assistant" && t != "user" {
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
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := block["type"].(string)
			switch typ {
			case "tool_use":
				if name, _ := block["name"].(string); name != "AskUserQuestion" {
					continue
				}
				id, _ := block["id"].(string)
				pendingID, pendingInput, pending = id, block["input"], true
			case "tool_result":
				answered, isStr := block["tool_use_id"].(string)
				if pending && isStr && pendingID == answered {
					pendingID, pendingInput, pending = "", nil, false
				}
			}
		}
	}
	if !pending {
		return "", nil, false
	}
	input, ok := pendingInput.(map[string]any)
	if !ok {
		return "", nil, false
	}
	qs, ok := input["questions"].([]any)
	if !ok || len(qs) == 0 {
		return "", nil, false
	}
	return pendingID, pendingInput, true
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

type Host interface {
	BotHost(ctx context.Context, botID string) (string, error)
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	ReadLocalTail(ctx context.Context, path string, max int64) (string, bool)
	RemotePendingTail(ctx context.Context, bot db.Bot, run db.Run, host string, max int64) (string, bool, error)
}

func QuestionPending(ctx context.Context, tasks ports.BgTasks, h Host, bot db.Bot, run db.Run, tool string) bool {
	host, err := h.BotHost(ctx, bot.ID)
	if err != nil {
		return false
	}
	var log string
	var ok bool
	if host == hostexec.LocalHost {
		if run.TranscriptPath == nil {
			return false
		}
		path := *run.TranscriptPath
		if !h.LocalTranscriptAllowed(ctx, bot, path) {
			return false
		}
		log, ok = h.ReadLocalTail(ctx, path, TailBytes)
	} else {
		log, ok = Bounded(ctx, tasks, RemoteReadTimeout, func(ctx context.Context) (string, bool, error) {
			return h.RemotePendingTail(ctx, bot, run, host, TailBytes)
		})
	}
	if !ok {
		return false
	}
	id, _, found := PendingAskEntry(log)
	return found && id == tool
}

func Bounded(ctx context.Context, tasks ports.BgTasks, timeout time.Duration, read func(context.Context) (string, bool, error)) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		s   string
		ok  bool
		err error
	}
	done := make(chan result, 1)
	tasks.Go(ctx, "pending-question remote read", func(context.Context) {
		var res result
		defer func() { done <- res }()
		s, ok, err := read(ctx)
		res = result{s, ok, err}
	})
	select {
	case r := <-done:
		if r.err != nil {
			slog.Debug("pending-question: remote transcript read failed", "error", r.err)
			return "", false
		}
		return r.s, r.ok
	case <-ctx.Done():
		slog.Debug("pending-question: remote transcript read timed out")
		return "", false
	}
}
