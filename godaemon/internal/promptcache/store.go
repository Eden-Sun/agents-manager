package promptcache

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	RemoteEvery         = 20 * time.Second
	RemoteBackwardBytes = 8 * 1024 * 1024
	contextFreshFor     = 5 * time.Minute
)

type RemoteRead func(ctx context.Context, offset *uint64, capBytes uint64) (ports.RemoteRollout, bool)

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

type SyncTotals struct {
	Total   CodexTotalUsage
	Context *int64
}

type entry struct {
	sessionID       string
	resumed         bool
	path            string
	hasPath         bool
	offset          uint64
	usage           *CodexUsage
	total           *CodexTotalUsage
	remoteAt        ports.MonoTime
	hasRemoteAt     bool
	remoteWideTried bool
	limits          *RateLimits
	limitsTaken     time.Time
	readAt          ports.MonoTime
	hasReadAt       bool
	calls           callTracker
	cold            []ColdCall
	rate            *ColdRate
	recache         int64
	status          *statusCall
	compactBefore   int64
	compacting      bool
	compactAfter    int64
}

type Store struct {
	clock    ports.Clock
	mu       sync.Mutex
	entries  map[string]*entry
	pricer   Pricer
	inflight map[string]struct{}
}

func New(clock ports.Clock) *Store {
	if clock == nil {
		panic("promptcache: clock 不能是 nil")
	}
	return &Store{clock: clock, entries: map[string]*entry{}, inflight: map[string]struct{}{}}
}

func (s *Store) entryLocked(runID string) *entry {
	e := s.entries[runID]
	if e == nil {
		e = &entry{}
		s.entries[runID] = e
	}
	return e
}

func (s *Store) RecordSessionTotal(sessionID string, total CodexTotalUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if e.sessionID == sessionID {
			t := total
			e.total = &t
		}
	}
}

func (s *Store) RetainRuns(active []string) {
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.entries {
		if _, ok := keep[id]; !ok {
			delete(s.entries, id)
		}
	}
}

func (s *Store) usage(runID string) (CodexUsage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.usage == nil || e.resumed {
		return CodexUsage{}, false
	}
	return *e.usage, true
}

func (s *Store) CodexContextPct(runID string) (float64, bool) {
	u, ok := s.usage(runID)
	if !ok || u.Window <= 0 {
		return 0, false
	}
	if u.Compacted {
		return 0, true
	}
	return float64(u.Input) / float64(u.Window) * 100, true
}

func (s *Store) CodexContextTokens(runID string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.resumed || e.usage == nil || e.usage.Input <= 0 || e.usage.Compacted || !e.hasReadAt || s.clock.Since(e.readAt) > contextFreshFor {
		return 0, false
	}
	return e.usage.Input, true
}

func (s *Store) CompactBefore(runID string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.compactBefore <= 0 {
		return 0, false
	}
	return e.compactBefore, true
}

func (s *Store) TakeCompactAfter(runID string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.compactAfter <= 0 {
		return 0, false
	}
	n := e.compactAfter
	e.compactAfter = 0
	return n, true
}

func trackCompactLocked(e *entry, u CodexUsage) {
	if e.usage != nil && !e.usage.Compacted && e.usage.Input > 0 && (u.Compacted || u.Input == 0) && !e.compacting {
		e.compactBefore, e.compacting = e.usage.Input, true
	}
	if e.compacting && !u.Compacted && u.Input > 0 {
		e.compactAfter, e.compacting = u.Input, false
	}
}

func applyReadingLocked(e *entry, u CodexUsage, t *CodexTotalUsage, found bool) (bool, *SyncTotals) {
	changed := found && (e.usage == nil || *e.usage != u)
	if found {
		trackCompactLocked(e, u)
		e.usage = &u
	}
	if !found || t == nil || (e.total != nil && *e.total == *t) {
		return changed, nil
	}
	tc := *t
	e.total = &tc
	ctx := u.Input
	return changed, &SyncTotals{Total: *t, Context: &ctx}
}

func (s *Store) RefreshLocal(ctx context.Context, files ports.LocalFS, runID, sessionID string, resolve func(context.Context) (string, bool)) (bool, *SyncTotals) {
	s.mu.Lock()
	e := s.entryLocked(runID)
	if e.sessionID != sessionID {
		*e = entry{sessionID: sessionID}
	}
	path, hasPath, offset := e.path, e.hasPath, e.offset
	s.mu.Unlock()

	if !hasPath {
		resolved, ok := resolve(ctx)
		if !ok {
			return false, nil
		}
		path = resolved
	}

	s.mu.Lock()
	known := false
	if cur := s.entries[runID]; cur != nil {
		known = cur.usage != nil
	}
	s.mu.Unlock()

	text, newOffset, err := ReadNew(ctx, files, path, offset)
	if err != nil {
		return false, nil
	}
	u, t, found := LastTokenCountWithTotal(text)
	if !found && !known && (!hasPath || newOffset != offset) {
		u, t, found = LastTokenCountWithTotalBefore(ctx, files, path, newOffset)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	e = s.entries[runID]
	if e == nil || e.sessionID != sessionID {
		return false, nil
	}
	e.path, e.hasPath = path, true
	e.offset = newOffset
	e.readAt, e.hasReadAt = s.clock.MonoNow(), true
	noteRateLimitsLocked(e, text)
	e.cold = append(e.cold, e.calls.feed(text)...)
	return applyReadingLocked(e, u, t, found)
}

func (s *Store) RefreshRemote(ctx context.Context, runID, sessionID string, read RemoteRead) (bool, *SyncTotals) {
	s.mu.Lock()
	e := s.entryLocked(runID)
	if e.sessionID != sessionID {
		*e = entry{sessionID: sessionID}
	}
	if e.hasRemoteAt && s.clock.Since(e.remoteAt) < RemoteEvery {
		s.mu.Unlock()
		return false, nil
	}
	e.remoteAt = s.clock.MonoNow()
	e.hasRemoteAt = true
	var offset *uint64
	if e.offset > 0 {
		o := e.offset
		offset = &o
	}
	known := e.usage != nil
	s.mu.Unlock()

	now, ok := read(ctx, offset, TailBytes)
	if !ok {
		return false, nil
	}
	u, t, found := LastTokenCountWithTotal(now.Text)
	if !found && !known && s.claimWide(runID, sessionID) {
		if wide, ok := read(ctx, nil, RemoteBackwardBytes); ok {
			now = wide
			u, t, found = LastTokenCountWithTotal(wide.Text)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	e = s.entries[runID]
	if e == nil || e.sessionID != sessionID {
		return false, nil
	}
	e.offset = now.Next
	e.readAt, e.hasReadAt = s.clock.MonoNow(), true
	noteRateLimitsLocked(e, now.Text)
	e.cold = append(e.cold, e.calls.feed(now.Text)...)
	return applyReadingLocked(e, u, t, found)
}

func (s *Store) claimWide(runID, sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.sessionID != sessionID || e.remoteWideTried {
		return false
	}
	e.remoteWideTried = true
	return true
}

func (s *Store) SpawnRemoteOnce(ctx context.Context, bg Spawner, runID string, work func(context.Context)) bool {
	s.mu.Lock()
	if _, busy := s.inflight[runID]; busy {
		s.mu.Unlock()
		return false
	}
	s.inflight[runID] = struct{}{}
	s.mu.Unlock()
	bg.Go(ctx, "prompt_cache.remote", func(ctx context.Context) {
		defer s.clearInflight(runID)
		work(ctx)
	})
	return true
}

func (s *Store) clearInflight(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, runID)
}
