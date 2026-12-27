package quota

import (
	"context"
	"log/slog"
	"path"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	coldBackfillDelay = 2 * time.Minute
	coldBackfillTries = 10
	coldBackfillBytes = 512 * 1024 * 1024
	coldBackfillPause = 50 * time.Millisecond
)

type CodexHomeUse struct {
	Home  string
	Key   string
	Model string
}

type ColdBackfill struct {
	Clock ports.Clock
	Files ports.LocalFS
	Homes func(ctx context.Context) (uses []CodexHomeUse, ready bool, err error)
	Store interface {
		AddColdSample(key string, s qm.ColdSample)
		NeedsColdSamples(key, model string) bool
	}
	MaxBytes int64
}

func (b ColdBackfill) Run(ctx context.Context) {
	for range coldBackfillTries {
		if b.wait(ctx, coldBackfillDelay) != nil {
			return
		}
		uses, ready, err := b.Homes(ctx)
		if err != nil {
			slog.Warn("codex cold cache backfill: could not list the codex homes", "error", err)
			continue
		}
		if ready {
			b.once(ctx, uses)
			return
		}
	}
}

func (b ColdBackfill) wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.Clock.After(d):
		return nil
	}
}

func (b ColdBackfill) once(ctx context.Context, uses []CodexHomeUse) {
	homes := b.certainHomes(ctx, uses)
	needed := map[string]bool{}
	for _, u := range uses {
		if b.Store.NeedsColdSamples(u.Key, u.Model) {
			needed[u.Key] = true
		}
	}
	type job struct {
		key  string
		file promptcache.RolloutFile
	}
	var jobs []job
	for sessions, key := range homes {
		if !needed[key] {
			continue
		}
		files, err := promptcache.RecentRollouts(ctx, b.Files, sessions, b.Clock.Now().Add(-qm.ColdKeep))
		if err != nil {
			slog.Warn("codex cold cache backfill: could not list the rollouts", "sessions", sessions, "error", err)
			continue
		}
		for _, f := range files {
			jobs = append(jobs, job{key, f})
		}
	}
	if len(jobs) == 0 {
		return
	}
	slices.SortStableFunc(jobs, func(x, y job) int { return y.file.MTime.Compare(x.file.MTime) })
	limit := b.MaxBytes
	if limit <= 0 {
		limit = coldBackfillBytes
	}
	pause := func(ctx context.Context) error { return b.wait(ctx, coldBackfillPause) }
	left, read, found := limit, 0, 0
	for _, j := range jobs {
		if left <= 0 || pause(ctx) != nil {
			break
		}
		n, err := promptcache.ScanColdCalls(ctx, b.Files, j.file, left, pause, func(c promptcache.ColdCall) {
			found++
			b.Store.AddColdSample(j.key, qm.ColdSample(c))
		})
		left -= n
		read++
		if err != nil {
			slog.Warn("codex cold cache backfill: a rollout was not read to its end", "path", j.file.Path, "error", err)
		}
	}
	slog.Info("codex cold cache backfill finished", "files", read, "of", len(jobs), "bytes", limit-left, "samples", found)
}

func (b ColdBackfill) certainHomes(ctx context.Context, uses []CodexHomeUse) map[string]string {
	keys, homes := map[string]map[string]bool{}, map[string]map[string]bool{}
	add := func(m map[string]map[string]bool, k, v string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	for _, u := range uses {
		sessions, err := b.Files.Canonicalize(ctx, path.Join(u.Home, "sessions"))
		if err != nil {
			continue
		}
		add(keys, sessions, u.Key)
		add(homes, u.Key, sessions)
	}
	out := map[string]string{}
	for sessions, of := range keys {
		for key := range of {
			if len(of) == 1 && len(homes[key]) == 1 {
				out[sessions] = key
			}
		}
	}
	return out
}
