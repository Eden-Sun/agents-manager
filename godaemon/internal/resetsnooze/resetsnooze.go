package resetsnooze

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

var SnoozeHours = [3]int64{1, 24, 72}

const (
	fileName     = "reset-offer-snooze.json"
	seenFileName = "push-reset-seen.json"
	isoLayout    = "2006-01-02T15:04:05.000Z"
)

type Store struct {
	FS  ports.LocalFS
	Dir string
}

func (s Store) path() string { return filepath.Join(s.Dir, fileName) }

func isoAt(t time.Time) string { return t.UTC().Format(isoLayout) }

func cmpTS(a, b string) int {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA == nil && errB == nil {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func (s Store) write(ctx context.Context, path string, v any) error {
	data, err := serdejson.Marshal(v)
	if err != nil {
		return err
	}
	return webpush.WritePrivate(ctx, s.FS, path, data)
}

func (s Store) Load(ctx context.Context, now time.Time) map[string]string {
	all := map[string]string{}
	if raw, err := s.FS.ReadFile(ctx, s.path(), 0); err == nil {
		if serdejson.Unmarshal(raw, &all) != nil || all == nil {
			all = map[string]string{}
		}
	}
	nowS := isoAt(now)
	live := map[string]string{}
	for k, until := range all {
		if cmpTS(until, nowS) > 0 {
			live[k] = until
		}
	}
	if len(live) != len(all) {
		_ = s.write(ctx, s.path(), live)
	}
	return live
}

func (s Store) SnoozedUntil(ctx context.Context, key string, now time.Time) (string, bool) {
	until, ok := s.Load(ctx, now)[key]
	return until, ok
}

func (s Store) SnoozedKeys(ctx context.Context, now time.Time) map[string]bool {
	out := map[string]bool{}
	for k := range s.Load(ctx, now) {
		out[k] = true
	}
	return out
}

func (s Store) Set(ctx context.Context, key string, until, now time.Time) (string, error) {
	live := s.Load(ctx, now)
	untilS := isoAt(until)
	live[key] = untilS
	if err := s.write(ctx, s.path(), live); err != nil {
		return "", err
	}
	s.forgetSeen(ctx, key)
	return untilS, nil
}

func (s Store) Clear(ctx context.Context, key string, now time.Time) (bool, error) {
	live := s.Load(ctx, now)
	if _, ok := live[key]; !ok {
		return false, nil
	}
	delete(live, key)
	if err := s.write(ctx, s.path(), live); err != nil {
		return false, err
	}
	return true, nil
}

func (s Store) Annotate(ctx context.Context, snap map[string]any, now time.Time) {
	live := s.Load(ctx, now)
	if len(live) == 0 {
		return
	}
	kinds, ok := snap["kinds"].(map[string]any)
	if !ok {
		return
	}
	for key, until := range live {
		if cell, ok := kinds[key].(map[string]any); ok {
			cell["reset_offer_snoozed_until"] = until
		}
	}
}

func (s Store) forgetSeen(ctx context.Context, key string) {
	file := filepath.Join(s.Dir, seenFileName)
	raw, err := s.FS.ReadFile(ctx, file, 0)
	if err != nil {
		return
	}
	var seen map[string]int64
	if serdejson.Unmarshal(raw, &seen) != nil || seen == nil {
		return
	}
	prefix := key + "|"
	before := len(seen)
	for id := range seen {
		if strings.HasPrefix(id, prefix) {
			delete(seen, id)
		}
	}
	if len(seen) != before {
		_ = s.write(ctx, file, seen)
	}
}
