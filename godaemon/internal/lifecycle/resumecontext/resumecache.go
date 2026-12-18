package resumecontext

import (
	"context"
	"encoding/json"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const ResumeCacheKey = promptcache.ResumeCacheKey

func ResumeCacheFromSessionStart(payload any, session string, at string) (map[string]any, bool) {
	expired, ok := get(payload, "prompt_cache_likely_expired")
	flag, isBool := expired.(bool)
	if !ok || !isBool || session == "" {
		return nil, false
	}
	entry := map[string]any{"session_id": session, "likely_expired": flag, "at": at}
	for key, out := range map[string]string{
		"estimated_cache_write_usd":   "estimated_cache_write_usd",
		"context_tokens":              "context_tokens",
		"seconds_since_last_response": "seconds_since_last_response",
	} {
		if v, ok := get(payload, key); ok {
			if n, ok := v.(json.Number); ok {
				entry[out] = n
			}
		}
	}
	if source, ok := str(payload, "source"); ok {
		entry["source"] = source
	}
	return entry, true
}

func RecordResumeCache(ctx context.Context, store *db.CoreStore, run ports.RunID, entry map[string]any) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		row, err := db.Fetch[db.Run](ctx, q, run)
		if err != nil || row == nil {
			return err
		}
		v, _ := decode(row.StatusJSON)
		status, ok := v.(map[string]any)
		if !ok {
			status = map[string]any{}
		}
		status[ResumeCacheKey] = entry
		raw, err := serdejson.MarshalSortedString(status)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", raw, run)
		return err
	})
}

func RetainResumeCache(incoming map[string]any, previous *string) {
	old, ok := decode(previous)
	if !ok || hasUsageWindow(incoming) {
		return
	}
	entry, ok := get(old, ResumeCacheKey)
	if !ok {
		return
	}
	held, _ := str(entry, "session_id")
	if session, ok := str(incoming, "session_id"); ok && session != held {
		return
	}
	incoming[ResumeCacheKey] = entry
}
