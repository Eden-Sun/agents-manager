package resumecontext

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	marker      = "_agm_resumed_context"
	modelKey    = "_agm_context_model"
	invalidated = "_agm_context_invalidated"
	candidates  = 64
)

func ContextKeys() []string { return []string{"context_window", marker, modelKey, invalidated} }

var usageKeys = []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"}

func get(v any, path ...string) (any, bool) {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[k]; !ok {
			return nil, false
		}
	}
	return v, true
}

func str(v any, path ...string) (string, bool) {
	x, _ := get(v, path...)
	s, ok := x.(string)
	return s, ok
}

func u64(v any, path ...string) (uint64, bool) {
	x, _ := get(v, path...)
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil
}

func f64(v any, path ...string) (float64, bool) {
	x, _ := get(v, path...)
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	return f, err == nil
}

func decode(raw *string) (any, bool) {
	if raw == nil {
		return nil, false
	}
	v, err := serdejson.DecodeAny(*raw)
	return v, err == nil
}

func usageSum(context any) (sum uint64) {
	for _, key := range usageKeys {
		n, _ := u64(context, "current_usage", key)
		sum += n
	}
	return sum
}

func hasUsage(context any) bool {
	pct, _ := f64(context, "used_percentage")
	total, _ := u64(context, "total_input_tokens")
	return pct > 0 || total > 0 || usageSum(context) > 0
}

func hasUsageWindow(status any) bool {
	window, ok := get(status, "context_window")
	return ok && hasUsage(window)
}

func sessionMatches(status any, session string) bool {
	found := false
	for _, key := range []string{"session_id", marker, invalidated} {
		if id, ok := get(status, key); ok {
			found = true
			if s, ok := id.(string); !ok || s != session {
				return false
			}
		}
	}
	return found
}

func modelMatches(source, target string) bool {
	if source == target {
		return true
	}
	alias := func(m string) bool { return slices.Contains([]string{"opus", "sonnet", "haiku", "fable"}, m) }
	if strings.Contains(source, "[") || strings.Contains(target, "[") || !(alias(source) || alias(target)) {
		return false
	}
	a, ok := runaux.ClaudeAliasOf(source)
	b, _ := runaux.ClaudeAliasOf(target)
	return ok && a == b
}

func sourceModel(status any, runtimeModel *string) (string, bool) {
	if m, ok := str(status, modelKey); ok {
		return m, true
	}
	if m, ok := str(status, "model", "id"); ok {
		return m, true
	}
	if runtimeModel != nil {
		return *runtimeModel, true
	}
	return "", false
}

func snapshot(previous any, session, model string) (map[string]any, bool) {
	window, ok := get(previous, "context_window")
	if !ok || !sessionMatches(previous, session) || !hasUsage(window) {
		return nil, false
	}
	status, _ := previous.(map[string]any)
	keys := []string{"context_window_size"}
	if promptcache.ClaudePctIsLegacy(status) {
		keys = append(keys, "used_percentage")
	}
	measured := map[string]any{}
	for _, key := range keys {
		if v, ok := get(window, key); ok {
			if n, ok := v.(json.Number); ok {
				measured[key] = n
			}
		}
	}
	tokens, found := usageSum(window), true
	if tokens == 0 {
		pct, hasPct := f64(measured, "used_percentage")
		size, hasSize := u64(measured, "context_window_size")
		if estimate := math.Round(pct * float64(size) / 100); hasPct && hasSize && estimate >= 1 {
			tokens = uint64(estimate)
		} else {
			tokens, found = u64(window, "total_input_tokens")
		}
	}
	if found {
		measured["total_input_tokens"] = json.Number(strconv.FormatUint(tokens, 10))
	}
	return map[string]any{"session_id": session, "context_window": measured, marker: session, modelKey: model}, true
}

func boundary(session string) map[string]any {
	return map[string]any{"session_id": session, invalidated: session}
}

type previousRun struct {
	status, runtimeModel *string
}

func history(ctx context.Context, q db.CoreConn, bot, run, session string) ([]previousRun, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf("SELECT status_json, runtime_model FROM runs\n"+
		"         WHERE bot_id = ? AND id != ? AND (native_session_id = ? OR resume_session_id = ?)\n"+
		"         ORDER BY started_at DESC, id DESC LIMIT %d", candidates), bot, run, session, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []previousRun
	for rows.Next() {
		var p previousRun
		if err := rows.Scan(db.StrictDests(&p.status, &p.runtimeModel)...); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func pick(previous []previousRun, session string, model *string) (map[string]any, bool) {
	for _, p := range previous {
		old, ok := decode(p.status)
		if !ok || !sessionMatches(old, session) {
			continue
		}
		if at, ok := str(old, invalidated); ok && at == session {
			return boundary(session), true
		}
		if !hasUsageWindow(old) {
			continue
		}
		source, ok := sourceModel(old, p.runtimeModel)
		if !ok || model == nil || !modelMatches(source, *model) || (p.runtimeModel != nil && !modelMatches(*p.runtimeModel, *model)) {
			return nil, false
		}
		return snapshot(old, session, source)
	}
	return nil, false
}

func Restore(ctx context.Context, store *db.CoreStore, bot ports.BotID, run ports.RunID, session string, model *string) error {
	var previous []previousRun
	if err := store.Read(func(q db.CoreConn) (err error) {
		previous, err = history(ctx, q, bot, run, session)
		return err
	}); err != nil {
		return err
	}
	status, ok := pick(previous, session, model)
	if !ok {
		return nil
	}
	raw, err := serdejson.MarshalString(status)
	if err != nil {
		return err
	}
	return store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET status_json = ? WHERE id = ? AND status_json IS NULL", raw, run)
		return err
	})
}

func IsRestored(status *string) bool {
	v, ok := decode(status)
	if !ok {
		return false
	}
	_, restored := get(v, marker)
	_, barrier := get(v, invalidated)
	return restored || barrier
}

func RetainUntilUsage(incoming map[string]any, previous *string) {
	old, ok := decode(previous)
	if !ok {
		return
	}
	session, ok := str(incoming, "session_id")
	if !ok {
		v, found := get(old, invalidated)
		if !found {
			v, _ = get(old, marker)
		}
		if s, ok := v.(string); ok {
			incoming[invalidated] = s
		}
		return
	}
	if !sessionMatches(old, session) || hasUsageWindow(incoming) {
		return
	}
	if _, ok := get(old, invalidated); ok {
		incoming[invalidated] = session
		return
	}
	if _, ok := get(old, marker); !ok {
		return
	}
	windowChanged, modelChanged := false, false
	if size, ok := u64(incoming, "context_window", "context_window_size"); ok {
		was, had := u64(old, "context_window", "context_window_size")
		windowChanged = !had || was != size
	}
	if model, ok := str(incoming, "model", "id"); ok {
		was, had := sourceModel(old, nil)
		modelChanged = !had || !modelMatches(was, model)
	}
	if windowChanged || modelChanged {
		incoming[invalidated] = session
		return
	}
	incoming["context_window"], _ = get(old, "context_window")
	incoming[marker] = session
	incoming[modelKey], _ = get(old, modelKey)
}

func Invalidate(ctx context.Context, store *db.CoreStore, run ports.RunID, session string) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		row, err := db.Fetch[db.Run](ctx, q, run)
		if err != nil {
			return err
		}
		if row == nil {
			return fmt.Errorf("run %s not found", run)
		}
		v, _ := decode(row.StatusJSON)
		status, ok := v.(map[string]any)
		if !ok {
			status = map[string]any{}
		}
		delete(status, "context_window")
		delete(status, marker)
		delete(status, modelKey)
		status["session_id"], status[invalidated] = session, session
		raw, err := serdejson.MarshalString(status)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", raw, run)
		return err
	})
}

func OnIdentity(ctx context.Context, store *db.CoreStore, run db.Run, session *string, compact bool) error {
	if compact {
		for _, fallback := range []*string{run.NativeSessionID, run.ResumeSessionID} {
			if session == nil {
				session = fallback
			}
		}
	}
	if session == nil {
		return nil
	}
	changed := run.NativeSessionID != nil && *run.NativeSessionID != *session
	if old, ok := decode(run.StatusJSON); ok {
		changed = !sessionMatches(old, *session)
	}
	if compact || changed {
		return Invalidate(ctx, store, run.ID, *session)
	}
	return nil
}
