package hookproc

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

var claudeRuntimeHooks = map[string]bool{
	"PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true,
	"PermissionRequest": true, "PermissionDenied": true, "Stop": true,
}

func (p *Processor) adoptHookRuntime(ctx context.Context, e *event, hookName string) {
	if e.provider != "claude" || e.run == nil || !claudeRuntimeHooks[hookName] ||
		!blankOrAbsent(e.body.Payload, "agent_id") || !blankOrAbsent(e.body.Payload, "agent_type") {
		return
	}
	if m, ok := member(e.body.Payload, "model"); ok && m != nil {
		p.Host.AdoptStatuslineModel(ctx, *e.run, e.body.Payload)
	}
	size, ok := hookWindowSize(e.body.Payload)
	if !ok || resumecontext.IsRestored(e.run.StatusJSON) {
		return
	}
	status := map[string]any{}
	if e.run.StatusJSON != nil {
		v, err := serdejson.DecodeAny(*e.run.StatusJSON)
		if status, ok = v.(map[string]any); err != nil || !ok {
			return
		}
	}
	window, _ := status["context_window"].(map[string]any)
	if window == nil {
		window = map[string]any{}
	}
	if was, ok := window["context_window_size"].(json.Number); ok && was.String() == size {
		return
	}
	window["context_window_size"] = json.Number(size)
	status["context_window"] = window
	next, err := serdejson.MarshalSortedString(status)
	if err != nil {
		return
	}
	n, err := p.exec(ctx, "UPDATE runs SET status_json = ? WHERE id = ? AND state IN ('starting','running') AND status_json IS ?", next, e.run.ID, e.run.StatusJSON)
	if err != nil {
		slog.Debug("could not record the hook's context window size, keeping the old value", "run", e.run.ID, "error", err)
		return
	}
	if n > 0 {
		e.run.StatusJSON = &next
		p.emitStatus(ctx, e.bot.ID)
	}
}

func hookWindowSize(payload any) (string, bool) {
	window, _ := member(payload, "context_window")
	raw, _ := member(window, "context_window_size")
	n, ok := raw.(json.Number)
	if !ok {
		return "", false
	}
	size, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil || size == 0 {
		return "", false
	}
	return strconv.FormatUint(size, 10), true
}
