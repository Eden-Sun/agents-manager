package core

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
)

type PendingTranscripts interface {
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	ReadLocalTail(ctx context.Context, path string, max int64) (string, bool)
}

type PendingRemoteTail interface {
	PendingTail(ctx context.Context, bot db.Bot, run db.Run, host string) (log string, ok bool, fresh bool)
}

type CodexAsyncSnapshots interface {
	Snapshot(ctx context.Context, bot db.Bot, run db.Run) (*codexasync.Snapshot, bool)
}

type JevHints interface {
	HintFor(ctx context.Context, bot db.Bot, runID, toolUseID string, input map[string]any, fresh bool) map[string]any
}

var _ PendingRemoteTail = (*pendingquestion.Remote)(nil)

func init() {
	deps.RouteGroup("/api/bots/{id}/pending-question", Group, deps.UserOnly, ready(pendingQuestionRoute))
}

func pendingQuestionRoute(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.pendingQuestion(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (rt *Runtime) pendingQuestion(ctx context.Context, id string) (map[string]any, error) {
	bot, err := botByID(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil {
		return nil, notFound("bot")
	}
	run, err := activeRun(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if run == nil {
		return nil, notFound("run")
	}
	null := map[string]any{"questions": nil, "jev_options": nil}
	if bot.Kind == "codex" {
		return rt.codexAsyncQuestion(ctx, *bot, *run)
	}
	if kinds.Harness(bot.Kind) != "claude" {
		return null, nil
	}
	if rt.Jev == nil {
		return nil, notWired("jev_hints")
	}
	var host string
	if err := rt.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, id)
		return err
	}); err != nil {
		return nil, up(err)
	}
	var log string
	var ok, fresh bool
	if host == hostexec.LocalHost {
		if rt.PendingLocal == nil {
			return nil, notWired("pending_question_local")
		}
		if run.TranscriptPath == nil || strings.TrimSpace(*run.TranscriptPath) == "" {
			return null, nil
		}
		path := *run.TranscriptPath
		if !rt.PendingLocal.LocalTranscriptAllowed(ctx, *bot, path) {
			return null, nil
		}
		log, ok = rt.PendingLocal.ReadLocalTail(ctx, path, pendingquestion.TailBytes)
		fresh = true
	} else {
		if rt.PendingRemote == nil {
			return nil, notWired("pending_question_remote")
		}
		log, ok, fresh = rt.PendingRemote.PendingTail(ctx, *bot, *run, host)
	}
	if !ok {
		return null, nil
	}
	toolUseID, input, found := pendingquestion.PendingAskEntry(log)
	if !found {
		return null, nil
	}
	fields, _ := input.(map[string]any)
	return map[string]any{
		"questions":   fields["questions"],
		"jev_options": nullableHint(rt.Jev.HintFor(ctx, *bot, run.ID, toolUseID, fields, fresh)),
	}, nil
}

func (rt *Runtime) PendingQuestionText(ctx context.Context, id string) string {
	out, err := rt.pendingQuestion(ctx, id)
	if err != nil {
		return ""
	}
	raw, err := json.Marshal(out["questions"])
	if err != nil {
		return ""
	}
	var questions []struct {
		Question any `json:"question"`
	}
	if json.Unmarshal(raw, &questions) != nil || len(questions) == 0 {
		return ""
	}
	text, _ := questions[0].Question.(string)
	return text
}

func nullableHint(hint map[string]any) any {
	if hint == nil {
		return nil
	}
	return hint
}

func (rt *Runtime) codexAsyncQuestion(ctx context.Context, bot db.Bot, run db.Run) (map[string]any, error) {
	if rt.CodexAsync == nil {
		return nil, notWired("codex_async_question")
	}
	snap, ok := rt.CodexAsync.Snapshot(ctx, bot, run)
	if !ok || snap == nil {
		return map[string]any{"questions": nil, "jev_options": nil, "async_screen": nil}, nil
	}
	questions := make([]any, 0, len(snap.Questions))
	for _, q := range snap.Questions {
		options := make([]any, 0, len(q.Options))
		for _, o := range q.Options {
			options = append(options, map[string]any{"label": o, "description": ""})
		}
		questions = append(questions, map[string]any{"question": q.Title, "header": "", "multiSelect": false, "options": options, "call_id": q.CallID, "index": q.Index})
	}
	var out any
	if len(questions) > 0 {
		out = questions
	}
	return map[string]any{
		"questions":    out,
		"jev_options":  nil,
		"async_screen": map[string]any{"expanded": snap.Screen.Expanded, "count": snap.Screen.Count},
	}, nil
}
