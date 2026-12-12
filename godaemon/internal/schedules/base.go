package schedules

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const BuildCooldown = 600 * time.Second

type Snapshot struct {
	SessionID      string  `json:"session_id"`
	TranscriptPath *string `json:"transcript_path"`
	LockedAt       string  `json:"locked_at"`
	LockedBy       string  `json:"locked_by"`
}

type failure struct {
	msg string
	at  time.Time
}

type BuildTracker struct {
	mu       sync.Mutex
	building map[string]int
	failed   map[string]failure
	now      func() time.Time
}

func NewBuildTracker() *BuildTracker {
	return &BuildTracker{building: map[string]int{}, failed: map[string]failure{}, now: time.Now}
}

func (b *BuildTracker) Begin(botID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.building[botID]++
}

func (b *BuildTracker) End(botID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.building[botID]; ok {
		if n <= 1 {
			delete(b.building, botID)
		} else {
			b.building[botID] = n - 1
		}
	}
}

func (b *BuildTracker) Fail(botID, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed[botID] = failure{msg: msg, at: b.now()}
}

func (b *BuildTracker) Succeed(botID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.failed, botID)
}

func (b *BuildTracker) RecentFailure(botID string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.failed[botID]
	if !ok || b.now().Sub(f.at) >= BuildCooldown {
		return "", false
	}
	return f.msg, true
}

func (b *BuildTracker) State(botID string) (string, *string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.building[botID] > 0 {
		return "building", nil, true
	}
	if f, ok := b.failed[botID]; ok {
		m := f.msg
		return "failed", &m, true
	}
	return "", nil, false
}

func SupportedBaseKind(kind string) bool {
	return kind == "codex" || kind == "agy"
}

func UnsupportedBase(botID string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "reason": "base_snapshot_unsupported_kind", "bot_id": botID}}
}

func GetSnapshot(ctx context.Context, q db.CoreConn, botID string) (*Snapshot, error) {
	var s Snapshot
	ok, err := scanOne(ctx, q, "SELECT session_id, transcript_path, locked_at, locked_by FROM bot_base_snapshots WHERE bot_id = ?", []any{botID}, &s.SessionID, &s.TranscriptPath, &s.LockedAt, &s.LockedBy)
	if err != nil || !ok {
		return nil, err
	}
	return &s, nil
}

func SnapshotView(s *Snapshot) map[string]any {
	return map[string]any{"locked": true, "session_id": s.SessionID, "locked_at": s.LockedAt, "locked_by": s.LockedBy}
}

func BaseStatusJSON(ctx context.Context, q db.CoreConn, tracker *BuildTracker, botID string) (map[string]any, error) {
	s, err := GetSnapshot(ctx, q, botID)
	if err != nil {
		return nil, err
	}
	v := map[string]any{"locked": false}
	if s != nil {
		v = SnapshotView(s)
	}
	v["build"] = nil
	if tracker != nil {
		if state, msg, ok := tracker.State(botID); ok {
			v["build"] = map[string]any{"state": state, "message": strOrNil(msg)}
		}
	}
	return v, nil
}

func LatestSession(ctx context.Context, q db.CoreConn, botID string) (string, *string, bool, error) {
	var sid string
	var transcript *string
	ok, err := scanOne(ctx, q, "SELECT native_session_id, transcript_path FROM runs WHERE bot_id = ? AND native_session_id IS NOT NULL ORDER BY started_at DESC, rowid DESC LIMIT 1", []any{botID}, &sid, &transcript)
	if err != nil || !ok || strings.TrimSpace(sid) == "" {
		return "", nil, false, err
	}
	return sid, transcript, true, nil
}

func noSession(botID string) *apierr.Error {
	return conflict(map[string]any{"error": "conflict", "reason": "base_snapshot_no_session", "bot_id": botID})
}

func FailureMessage(body map[string]any, fallback string) string {
	if m, ok := body["message"].(string); ok {
		return m
	}
	if r, ok := body["reason"].(string); ok {
		return r
	}
	return fallback
}

func RequireKindTx(ctx context.Context, q db.CoreConn, botID string) *apierr.Error {
	kind, err := scalarString(ctx, q, "SELECT kind FROM bots WHERE id = ?", botID)
	if err != nil {
		return dbErr(err)
	}
	if kind == nil || !SupportedBaseKind(*kind) {
		return UnsupportedBase(botID)
	}
	return nil
}
