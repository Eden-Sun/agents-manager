package webpush

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const snoozeISO = "2006-01-02T15:04:05.000Z"

var SnoozeHours = [3]int64{1, 24, 72}

func snoozePath(dir string) string { return filepath.Join(dir, "reset-offer-snooze.json") }

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

type ResetSnooze struct {
	FS      ports.LocalFS
	DataDir string
}

var _ ResetSnoozeReader = ResetSnooze{}

func (r ResetSnooze) readMap(ctx context.Context, path string, into any) bool {
	raw, err := r.FS.ReadFile(ctx, path, 0)
	if err != nil {
		return false
	}
	return serdejson.Unmarshal(raw, into) == nil
}

func (r ResetSnooze) write(ctx context.Context, path string, v any) error {
	data, err := serdejson.Marshal(v)
	if err != nil {
		data = nil
	}
	return WritePrivate(ctx, r.FS, path, data)
}

func (r ResetSnooze) Load(ctx context.Context, now time.Time) map[string]string {
	all := map[string]string{}
	if !r.readMap(ctx, snoozePath(r.DataDir), &all) || all == nil {
		all = map[string]string{}
	}
	nowS := now.UTC().Format(snoozeISO)
	live := map[string]string{}
	for k, until := range all {
		if cmpTS(until, nowS) > 0 {
			live[k] = until
		}
	}
	if len(live) != len(all) {
		_ = r.write(ctx, snoozePath(r.DataDir), live)
	}
	return live
}

func (r ResetSnooze) SnoozedKeys(ctx context.Context, now time.Time) map[string]bool {
	out := map[string]bool{}
	for k := range r.Load(ctx, now) {
		out[k] = true
	}
	return out
}

func (r ResetSnooze) SnoozedUntil(ctx context.Context, key string, now time.Time) (string, bool) {
	until, ok := r.Load(ctx, now)[key]
	return until, ok
}

func (r ResetSnooze) Set(ctx context.Context, key string, until, now time.Time) (string, error) {
	live := r.Load(ctx, now)
	untilS := until.UTC().Format(snoozeISO)
	live[key] = untilS
	if err := r.write(ctx, snoozePath(r.DataDir), live); err != nil {
		return "", err
	}
	r.forgetSeen(ctx, key)
	return untilS, nil
}

func (r ResetSnooze) Clear(ctx context.Context, key string, now time.Time) (bool, error) {
	live := r.Load(ctx, now)
	if _, ok := live[key]; !ok {
		return false, nil
	}
	delete(live, key)
	if err := r.write(ctx, snoozePath(r.DataDir), live); err != nil {
		return false, err
	}
	return true, nil
}

func (r ResetSnooze) forgetSeen(ctx context.Context, key string) {
	var seen map[string]int64
	if !r.readMap(ctx, resetSeenPath(r.DataDir), &seen) || seen == nil {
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
		_ = r.write(ctx, resetSeenPath(r.DataDir), seen)
	}
}
