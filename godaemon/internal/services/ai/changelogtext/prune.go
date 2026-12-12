package changelogtext

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	maxCoveredLedgers = 100
	scanBatch         = 200
	deleteBatch       = 40
	ledgerLifetime    = 30 * 24 * time.Hour
)

func finishedBefore(a attempt, limit, now time.Time) bool {
	if a.State != stateCompleted && a.State != stateInterrupted && a.State != stateFailed || a.FinishedAt == nil {
		return false
	}
	start, ok := triageledger.ParseTime(a.StartedAt)
	end, done := triageledger.ParseTime(*a.FinishedAt)
	if !ok || !done || !start.Before(limit) || !end.Before(limit) || end.Before(start) {
		return false
	}
	if a.RetryAfter == nil {
		return true
	}
	retry, ok := triageledger.ParseTime(*a.RetryAfter)
	return ok && retry.Before(now)
}

func completed(j job) bool { return j.Status == stateCompleted && j.settled() }

func prunable(j job, now time.Time) bool {
	return completed(j) && !slices.ContainsFunc(j.Attempts, func(a attempt) bool { return !finishedBefore(a, now.Add(-time.Hour), now) })
}

func expired(j job, now time.Time) bool {
	return !slices.ContainsFunc(j.Attempts, func(a attempt) bool { return !finishedBefore(a, now.Add(-ledgerLifetime), now) })
}

func sourceSet(j job) map[sourceHash]bool {
	out := map[sourceHash]bool{}
	for _, s := range j.Source {
		out[s] = true
	}
	return out
}

func strictlyCovered(j, by job) bool {
	if j.Fingerprint == by.Fingerprint || j.Scope == "" || j.Scope != by.Scope || !completed(by) {
		return false
	}
	have, want := sourceSet(by), sourceSet(j)
	if len(want) == 0 || len(want) >= len(have) {
		return false
	}
	for s := range want {
		if !have[s] || !slices.ContainsFunc(by.Sections, func(o outSection) bool {
			return o.Version == s.Version && strings.TrimSpace(o.Body) != ""
		}) {
			return false
		}
	}
	return true
}

type pruneItem struct{ fp, witness string }

func planPrune(jobs []job, now time.Time) []pruneItem {
	var out []pruneItem
	var candidates, witnesses []job
	for _, j := range jobs {
		old := prunable(j, now)
		if old && expired(j, now) {
			out = append(out, pruneItem{fp: j.Fingerprint})
			continue
		}
		if completed(j) {
			witnesses = append(witnesses, j)
		}
		if old {
			candidates = append(candidates, j)
		}
	}
	type pair struct {
		fp, witness string
		finished    time.Time
	}
	var pairs []pair
	needed := map[string]bool{}
	for _, j := range candidates {
		best, size := "", 0
		for _, w := range witnesses {
			if n := len(sourceSet(w)); n >= size && strictlyCovered(j, w) {
				best, size = w.Fingerprint, n
			}
		}
		if best == "" {
			continue
		}
		p := pair{fp: j.Fingerprint, witness: best}
		for _, a := range j.Attempts {
			if t, ok := triageledger.ParseTime(*a.FinishedAt); ok && t.After(p.finished) {
				p.finished = t
			}
		}
		pairs, needed[best] = append(pairs, p), true
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return a.finished.Compare(b.finished) })
	excess := len(pairs) - maxCoveredLedgers
	for _, p := range pairs {
		if excess <= 0 {
			break
		}
		if !needed[p.fp] {
			out, excess = append(out, pruneItem{p.fp, p.witness}), excess-1
		}
	}
	return out
}

func (s *Service) schedulePrune() {
	if s.pruning.CompareAndSwap(false, true) {
		s.Spawn(func(ctx context.Context) {
			defer s.pruning.Store(false)
			s.prune(ctx)
		})
	}
}

func (s *Service) prune(ctx context.Context) {
	st := s.store()
	var jobs []job
	for paths := range slices.Chunk(st.jsonPaths(ctx, st.hot()), scanBatch) {
		s.gate.Lock()
		for _, p := range paths {
			if j, err := st.loadStrict(ctx, p); err == nil {
				jobs = append(jobs, j)
			}
		}
		s.gate.Unlock()
	}
	for items := range slices.Chunk(planPrune(jobs, s.Clock.Now()), deleteBatch) {
		s.gate.Lock()
		for _, it := range items {
			s.pruneOne(ctx, st, it, s.Clock.Now())
		}
		s.gate.Unlock()
	}
}

func (s *Service) pruneOne(ctx context.Context, st store, it pruneItem, now time.Time) {
	path := st.path(it.fp)
	j, err := st.loadStrict(ctx, path)
	if err != nil || !prunable(j, now) {
		return
	}
	if it.witness == "" {
		if !expired(j, now) {
			return
		}
	} else if by, err := st.loadStrict(ctx, st.path(it.witness)); err != nil || !strictlyCovered(j, by) {
		return
	}
	if !st.keepArchive(ctx, j) {
		return
	}
	if err := s.Files.Remove(ctx, path); err != nil {
		slog.Warn("failed to remove changelog translation ledger", "fingerprint", it.fp, "error", err)
	}
}

func (s store) keepArchive(ctx context.Context, j job) bool {
	path := s.archivePath(j.Fingerprint)
	kept, err := s.loadStrict(ctx, path)
	switch {
	case errors.Is(err, errMissing):
		kept = j
		kept.Attempts = slices.Clone(j.Attempts)
	case err != nil:
		slog.Warn("corrupted changelog usage archive; aborting archive to avoid data loss", "path", path)
		return false
	}
	if len(kept.Sections) == 0 {
		kept.Summary, kept.Sections, kept.Source = j.Summary, j.Sections, j.Source
	}
	for _, a := range j.Attempts {
		old := kept.attempt(a.ID)
		if old == nil {
			kept.Attempts = append(kept.Attempts, a)
		} else if !reflect.DeepEqual(*old, a) {
			s.keepConflict(ctx, j)
			return false
		}
	}
	if err := s.save(ctx, path, kept); err != nil {
		slog.Warn("failed to save changelog usage archive", "path", path, "error", err)
		return false
	}
	return true
}

func (s store) keepConflict(ctx context.Context, j job) {
	slog.Warn("conflicting attempt payload in changelog usage archive; fail-closed", "fingerprint", j.Fingerprint)
	j.Summary, j.Sections, j.Source = []string{}, []outSection{}, []sourceHash{}
	raw, err := serdejson.MarshalPretty(j)
	if err != nil {
		return
	}
	path := filepath.Join(s.archive(), j.Fingerprint+"."+bodyHash(string(raw))+".conflict.json")
	have, err := s.files.ReadFile(ctx, path, 0)
	switch {
	case err == nil && !bytes.Equal(have, raw):
		slog.Warn("existing conflict archive file has different content; refusing to overwrite", "path", path)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		slog.Warn("failed to inspect existing conflict archive file", "path", path, "error", err)
	case err != nil:
		if err := s.save(ctx, path, j); err != nil {
			slog.Warn("failed to save conflict changelog usage archive", "path", path, "error", err)
		}
	}
}
