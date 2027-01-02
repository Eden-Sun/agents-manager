package quota

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

type Fence struct {
	Host       string
	Generation uint64
}

type Hosts interface {
	IsCurrent(f *Fence) bool
}

type Emit func(kind string, payload map[string]any)

type Store struct {
	mu         sync.Mutex
	quotas     map[string]Quota
	stale      map[string]struct{}
	clearedAt  map[string]time.Time
	grokClears map[string]*GrokPctClear
	flushed    map[string]time.Time
	fableHeld  map[string]time.Time
	dataDir    string
	ids        Identities
	hosts      Hosts
	cache      Cache
	emit       Emit
	writes     *keyedLocks
	rules      claudeRules
	sampled    map[sampleKey][]quotaratio.Sample
	ratios     map[sampleKey]WeekRatio
	cold       map[coldKey][]ColdSample
}

func NewStore(dataDir string, ids Identities, hosts Hosts, cache Cache, emit Emit) *Store {
	return &Store{
		quotas:     map[string]Quota{},
		stale:      map[string]struct{}{},
		clearedAt:  map[string]time.Time{},
		grokClears: map[string]*GrokPctClear{},
		flushed:    map[string]time.Time{},
		fableHeld:  map[string]time.Time{},
		dataDir:    dataDir,
		ids:        ids,
		hosts:      hosts,
		cache:      cache,
		emit:       emit,
		writes:     newKeyedLocks(),
		sampled:    map[sampleKey][]quotaratio.Sample{},
		ratios:     map[sampleKey]WeekRatio{},
		cold:       map[coldKey][]ColdSample{},
	}
}

func (s *Store) Get(key string) (Quota, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.quotas[key]
	return q.Clone(), ok
}

func (s *Store) IsStale(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.stale[key]
	return ok
}

func (s *Store) clearedKey(key string) string {
	return s.dataDir + "\x00" + key
}

func (s *Store) pctClearMark(key string, bucket *string) string {
	base := s.clearedKey(key)
	if bucket != nil {
		switch *bucket {
		case AgyGeminiBucket, AgyGeminiWeeklyBucket:
			return base + "\x00gemini"
		case AgyClaudeGPTBucket, AgyClaudeGPTWeeklyBucket:
			return base + "\x00claude_gpt"
		}
	}
	return base
}

func (s *Store) forgetGrokPctClearLocked(key string) {
	base := s.clearedKey(key)
	delete(s.grokClears, base)
	delete(s.grokClears, base+"\x00gemini")
	delete(s.grokClears, base+"\x00claude_gpt")
}

func (s *Store) recalibrateForKeyLocked(key string, hit LimitHit, fresh *Quota, grokPct bool, now time.Time) *LimitHit {
	if grokPct && (GrokReadingClearsHit(&hit, fresh, now) || AgyReadingClearsHit(&hit, fresh, now)) {
		mark := s.pctClearMark(key, hit.Bucket)
		if GrokPctClearAllowed(s.grokClears, mark, &hit, now) {
			NoteGrokPctClear(s.grokClears, mark, &hit, now)
			return nil
		}
	}
	return recalibrateLimitHitAt(hit, fresh, now, false)
}

func (s *Store) persist(key string, q Quota) {
	raw, err := json.Marshal(q)
	if err != nil {
		slog.Warn("cannot serialize quota cache", "key", key, "error", err)
		return
	}
	if err := s.cache.Save(context.Background(), key, string(raw), q.UpdatedAt); err != nil {
		slog.Warn("cannot persist quota cache", "key", key, "error", err)
	}
	s.saveSamples(key, q)
}

func (s *Store) persistForce(key string, q Quota) {
	raw, err := json.Marshal(q)
	if err != nil {
		slog.Warn("cannot serialize quota cache", "key", key, "error", err)
		return
	}
	if fc, ok := s.cache.(interface {
		SaveForce(ctx context.Context, key, raw, updatedAt string) error
	}); ok {
		if err := fc.SaveForce(context.Background(), key, string(raw), q.UpdatedAt); err != nil {
			slog.Warn("cannot persist quota cache", "key", key, "error", err)
		}
		return
	}
	if err := s.cache.Save(context.Background(), key, string(raw), q.UpdatedAt); err != nil {
		slog.Warn("cannot persist quota cache", "key", key, "error", err)
	}
}

func (s *Store) deleteCache(key string) {
	if err := s.cache.Delete(context.Background(), key); err != nil {
		slog.Warn("cannot delete quota cache", "key", key, "error", err)
	}
}

func (s *Store) emitQuota(host, key string, q Quota, stale bool) {
	if s.emit == nil {
		return
	}
	value, _ := s.valueWithRatio(key, q, stale)
	s.emit("quota_updated", map[string]any{"kind": key, "host": host, "quota": value})
}

func QuotaValue(q Quota, stale bool) (map[string]any, error) {
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	m["stale"] = stale
	return m, nil
}

func (s *Store) staleSplitKeys(host, kind string) []string {
	prefix := QuotaKey(host, kind+":")
	s.mu.Lock()
	var candidates []string
	for k := range s.quotas {
		if strings.HasPrefix(k, prefix) {
			candidates = append(candidates, k)
		}
	}
	s.mu.Unlock()
	sort.Strings(candidates)
	var stale []string
	for _, key := range candidates {
		rest := key[len(prefix):]
		if QuotaBaseForHost(s.ids, host, kind, &rest) == kind {
			stale = append(stale, key)
		}
	}
	return stale
}

func (s *Store) Set(host, base string, q Quota) {
	s.setInner(host, base, q, nil)
}

func (s *Store) SetFenced(host, base string, q Quota, fence *Fence) error {
	if !s.setInner(host, base, q, fence) {
		return StaleFenceError{Host: host}
	}
	return nil
}

func (s *Store) setInner(host, base string, q Quota, fence *Fence) bool {
	q.Host = host
	key := QuotaKey(host, base)
	if IsRetiredAgyQuotaKey(key) {
		if fence != nil && !s.hosts.IsCurrent(fence) {
			return false
		}
		s.forget(key)
		return true
	}
	sanitizePercentages(&q, key)
	s.stripNoFiveHour(key, &q)
	var stale []string
	if !strings.Contains(base, ":") {
		stale = s.staleSplitKeys(host, base)
	}
	writeKeys := append([]string{key}, stale...)
	sort.Strings(writeKeys)
	writeKeys = dedupe(writeKeys)
	releases := make([]func(), 0, len(writeKeys))
	for _, wk := range writeKeys {
		releases = append(releases, s.writes.Lock(wk))
	}
	releaseAll := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	defer releaseAll()

	bringsOwnHit := q.LimitHit != nil
	fresh := q.Clone()
	now := clock()

	s.mu.Lock()
	if fence != nil && !s.hosts.IsCurrent(fence) {
		s.mu.Unlock()
		return false
	}
	prev, hasPrev := s.quotas[key]
	if q.Source == CodexRolloutSource && hasPrev && !keepNewerReadings(&q, prev) {
		s.mu.Unlock()
		return true
	}
	fableText := q.fableText
	q.fableText = false
	pending := q.fablePending
	q.fablePending = false
	if fableText && hasPrev && keepStoredFable(prev.Fable, q.Fable, now) {
		q.Fable = nil
	}
	if q.Source == "statusline" && hasPrev {
		view := prev.Clone()
		s.stripNoFiveHour(key, &view)
		if clash := guardStatuslineWindows(&view, &q, now); clash != nil {
			s.mu.Unlock()
			slog.Debug("discarded a stale Claude statusline quota snapshot", "host", host, "key", key, "bucket", clash.bucket,
				"previous_reset", clash.prevReset, "incoming_reset", clash.incomingReset)
			return true
		}
	}
	_, flagged := s.stale[key]
	for _, k := range stale {
		if _, ok := s.quotas[k]; ok {
			delete(s.quotas, k)
			slog.Info("dropped a split quota key that now resolves to the bare key", "host", host, "stale", k, "bare", key)
		}
	}
	stamp := q.UpdatedAt
	if strings.TrimSpace(stamp) == "" {
		stamp = NowString()
	}
	for _, w := range []**Window{&q.FiveHour, &q.SevenDay, &q.Fable, &q.ArgonWeekly, &q.ClaudeGPTFiveHour, &q.ClaudeGPTWeekly} {
		if *w != nil && (*w).ObservedAt == nil {
			(*w).ObservedAt = strp(stamp)
		}
	}
	if s.holdFableLocked(key, pending, prev, now) {
		q.UpdatedAt = prev.UpdatedAt
	}
	if hasPrev {
		s.inheritLocked(&q, prev, &fresh, now)
	}
	s.recalibrateAndExpireLocked(key, &q, &fresh, bringsOwnHit, now)
	if hasPrev {
		resetPairs(&q, &prev, now)
	}
	if q.Plan == nil && hasPrev {
		q.Plan = copyStr(prev.Plan)
	}
	s.applyClaudeQuotaRules(key, &q)
	s.quotas[key] = q.Clone()
	for _, old := range append([]string{key}, stale...) {
		delete(s.stale, old)
	}
	repeat := hasPrev && !flagged && fence == nil && len(stale) == 0 && s.repeatedStatuslineLocked(key, prev, q, now)
	if !repeat {
		s.flushed[key] = now
	}
	s.mu.Unlock()

	if repeat {
		return true
	}
	for _, old := range stale {
		s.deleteCache(old)
	}
	s.persist(key, q)
	if fence != nil {
		s.mu.Lock()
		cur, ok := s.quotas[key]
		s.mu.Unlock()
		if !s.hosts.IsCurrent(fence) {
			if ok {
				s.persist(key, cur)
			} else {
				s.deleteCache(key)
			}
			return true
		}
	}
	releaseAll()
	releases = nil
	s.emitQuota(host, key, q, false)
	return true
}

const RepeatFlushEvery = time.Minute

func (s *Store) repeatedStatuslineLocked(key string, prev, q Quota, now time.Time) bool {
	last, seen := s.flushed[key]
	return seen && q.Source == "statusline" && now.Sub(last) < RepeatFlushEvery && sameReading(prev, q)
}

func sameReading(a, b Quota) bool {
	a, b = a.Clone(), b.Clone()
	for _, q := range []*Quota{&a, &b} {
		q.UpdatedAt = ""
		for _, w := range []*Window{q.FiveHour, q.SevenDay, q.Fable, q.ArgonWeekly, q.ClaudeGPTFiveHour, q.ClaudeGPTWeekly} {
			if w != nil {
				w.ObservedAt = nil
			}
		}
	}
	return reflect.DeepEqual(a, b)
}

func clearsLoginExpired(source string) bool {
	switch source {
	case "codex-app-server", claudeUsageSource, grokUsageSource, "agy-usage", "muse-usage":
		return true
	}
	return false
}

func (s *Store) inheritLocked(q *Quota, prev Quota, fresh *Quota, now time.Time) {
	if q.ErrorReason == nil && prev.ErrorReason != nil && *prev.ErrorReason == ErrorReasonLoginExpired && !clearsLoginExpired(q.Source) {
		q.ErrorReason = copyStr(prev.ErrorReason)
	}
	if q.Fable == nil && !fableDropped(q.Source, prev.Fable, fresh, now) {
		q.Fable = prev.Fable.Clone()
	}
	if q.ArgonWeekly == nil && q.Source != "agy-usage" {
		q.ArgonWeekly = prev.ArgonWeekly.Clone()
	}
	if q.Source != "agy-usage" {
		if q.ClaudeGPTFiveHour == nil {
			q.ClaudeGPTFiveHour = prev.ClaudeGPTFiveHour.Clone()
		}
		if q.ClaudeGPTWeekly == nil {
			q.ClaudeGPTWeekly = prev.ClaudeGPTWeekly.Clone()
		}
	}
	if q.Source != "codex-app-server" && (q.FiveHour == nil || q.SevenDay == nil) {
		if q.FiveHour == nil {
			q.FiveHour = prev.FiveHour.Clone()
		}
		if q.SevenDay == nil {
			q.SevenDay = prev.SevenDay.Clone()
		}
	}
	if q.ResetCredits == nil {
		planChanged := q.Source == "codex-app-server" && q.Plan != nil && prev.Plan != nil && *q.Plan != *prev.Plan
		if !planChanged {
			if prev.ResetCredits != nil {
				rc := *prev.ResetCredits
				rc.Credits = slices.Clone(rc.Credits)
				q.ResetCredits = &rc
			}
		}
	}
	if q.LimitHit == nil && prev.LimitHit != nil {
		hit := prev.LimitHit
		planChanged := q.Source == "codex-app-server" && q.Plan != nil && prev.Plan != nil && *q.Plan != *prev.Plan &&
			CodexReadingAfterHit(hit, fresh)
		if !planChanged {
			h := *hit
			q.LimitHit = &h
		}
	}
}

func fableDropped(source string, old *Window, fresh *Quota, now time.Time) bool {
	if source != claudeUsageSource || fresh.SevenDay == nil || old == nil {
		return false
	}
	if old.ResetsAt != nil {
		return AlreadyPast(old.ResetsAt, now)
	}
	if old.ObservedAt == nil {
		return false
	}
	observed, ok := ParseUTC(*old.ObservedAt)
	return ok && now.Sub(observed) >= SevenDayLen
}

func (s *Store) recalibrateAndExpireLocked(key string, q *Quota, fresh *Quota, bringsOwnHit bool, now time.Time) {
	if !bringsOwnHit {
		taken := q.LimitHit
		q.LimitHit = nil
		if taken != nil {
			q.LimitHit = s.recalibrateForKeyLocked(key, *taken, fresh, true, now)
		}
	}
	if LimitHitExpired(q.LimitHit, now) {
		q.LimitHit = nil
		s.forgetGrokPctClearLocked(key)
	}
}

func resetPairs(q *Quota, prev *Quota, now time.Time) {
	pairs := []struct{ now, old **Window }{
		{&q.FiveHour, &prev.FiveHour}, {&q.SevenDay, &prev.SevenDay}, {&q.Fable, &prev.Fable},
		{&q.ArgonWeekly, &prev.ArgonWeekly}, {&q.ClaudeGPTFiveHour, &prev.ClaudeGPTFiveHour}, {&q.ClaudeGPTWeekly, &prev.ClaudeGPTWeekly},
	}
	for _, p := range pairs {
		w, old := *p.now, *p.old
		if w == nil || old == nil {
			continue
		}
		if w.ResetsAt == nil && !AlreadyPast(old.ResetsAt, now) {
			w.ResetsAt = copyStr(old.ResetsAt)
		}
	}
}

func copyStr(s *string) *string {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

func (s *Store) forget(key string) {
	release := s.writes.Lock(key)
	s.mu.Lock()
	delete(s.quotas, key)
	delete(s.stale, key)
	s.mu.Unlock()
	s.deleteCache(key)
	release()
}

func (s *Store) ClearLimitHit(host, base string) {
	key := QuotaKey(host, base)
	release := s.writes.Lock(key)
	s.mu.Lock()
	s.clearedAt[s.clearedKey(key)] = clock()
	s.forgetGrokPctClearLocked(key)
	q, ok := s.quotas[key]
	if !ok || q.LimitHit == nil {
		s.mu.Unlock()
		release()
		return
	}
	q.LimitHit = nil
	s.quotas[key] = q
	out := q.Clone()
	_, stale := s.stale[key]
	s.mu.Unlock()
	s.persistForce(key, out)
	release()
	s.emitQuota(host, key, out, stale)
}

func (s *Store) ClearLimitHitIfOlderThan(host, base string, success time.Time) bool {
	key := QuotaKey(host, base)
	release := s.writes.Lock(key)
	s.mu.Lock()
	q, ok := s.quotas[key]
	if !ok || q.LimitHit == nil {
		s.mu.Unlock()
		release()
		return false
	}
	hitAt, ok := ParseUTC(q.LimitHit.At)
	if !ok || !hitAt.Before(success) {
		s.mu.Unlock()
		release()
		return false
	}
	q.LimitHit = nil
	s.quotas[key] = q
	out := q.Clone()
	s.forgetGrokPctClearLocked(key)
	ck := s.clearedKey(key)
	if slot, ok := s.clearedAt[ck]; !ok || slot.Before(success) {
		s.clearedAt[ck] = success
	}
	_, stale := s.stale[key]
	s.mu.Unlock()
	s.persistForce(key, out)
	release()
	s.emitQuota(host, key, out, stale)
	return true
}

func (s *Store) SeedLimitHit(host, base, until, message string, bucket *string) bool {
	t, ok := ParseUTC(until)
	if !ok || !t.After(clock()) {
		return false
	}
	key := QuotaKey(host, base)
	if bucket != nil && *bucket == "five_hour" && s.NoFiveHour(key) {
		return false
	}
	release := s.writes.Lock(key)
	s.mu.Lock()
	if q, ok := s.quotas[key]; ok && q.LimitHit != nil && !LimitHitExpired(q.LimitHit, clock()) {
		keep := true
		if q.LimitHit.Until != nil {
			if prev, ok := ParseUTC(*q.LimitHit.Until); ok {
				keep = !prev.Before(t)
			}
		}
		if keep {
			s.mu.Unlock()
			release()
			return false
		}
	}
	now := NowString()
	q, ok := s.quotas[key]
	if !ok {
		q = Quota{UpdatedAt: now, Source: ParkedSource, Host: host}
	}
	u := until
	q.LimitHit = &LimitHit{Message: message, Until: &u, At: now, Bucket: bucket}
	q.UpdatedAt = now
	s.quotas[key] = q
	out := q.Clone()
	_, stale := s.stale[key]
	s.mu.Unlock()
	s.persistForce(key, out)
	release()
	s.emitQuota(host, key, out, stale)
	return true
}

func (s *Store) SetErrorReason(host, base, reason string, fence *Fence) bool {
	key := QuotaKey(host, base)
	release := s.writes.Lock(key)
	s.mu.Lock()
	if fence != nil && !s.hosts.IsCurrent(fence) {
		s.mu.Unlock()
		release()
		return false
	}
	q, ok := s.quotas[key]
	if !ok {
		q = Quota{UpdatedAt: NowString(), Source: "codex-app-server", Host: host}
	}
	r := reason
	q.ErrorReason = &r
	s.quotas[key] = q
	out := q.Clone()
	_, stale := s.stale[key]
	s.mu.Unlock()
	s.persistForce(key, out)
	release()
	s.emitQuota(host, key, out, stale)
	return true
}

func (s *Store) RestoreLimitHit(host, base string, hit LimitHit) bool {
	if LimitHitExpired(&hit, clock()) {
		return false
	}
	key := QuotaKey(host, base)
	if s.IgnoresHit(key, &hit) {
		return false
	}
	release := s.writes.Lock(key)
	s.mu.Lock()
	out, ok := s.restoreLocked(key, host, hit, clock())
	stale := false
	if ok {
		_, stale = s.stale[key]
	}
	s.mu.Unlock()
	if ok {
		s.persist(key, out)
	}
	release()
	if ok {
		s.emitQuota(host, key, out, stale)
	}
	return ok
}

func (s *Store) restoreLocked(key, host string, hit LimitHit, now time.Time) (Quota, bool) {
	prev, hasPrev := s.quotas[key]
	if hasPrev && prev.LimitHit == nil && hit.Bucket == nil && hit.Until == nil && CodexReadingAfterHit(&hit, &prev) {
		return Quota{}, false
	}
	if hasPrev {
		_, stale := s.stale[key]
		h := s.recalibrateForKeyLocked(key, hit, &prev, !stale, now)
		if h == nil {
			return Quota{}, false
		}
		hit = *h
	}
	if hasPrev && prev.LimitHit != nil && !LimitHitExpired(prev.LimitHit, now) {
		keep := true
		if p, ok := optTime(prev.LimitHit.Until); ok {
			if n, ok := optTime(hit.Until); ok {
				keep = !p.Before(n)
			} else {
				keep = false
			}
		}
		if keep {
			return Quota{}, false
		}
	}
	nowStr := NowString()
	q := prev
	if !hasPrev {
		q = Quota{UpdatedAt: nowStr, Source: HeldSource, Host: host}
	}
	q.LimitHit = &hit
	q.UpdatedAt = nowStr
	s.quotas[key] = q.Clone()
	return q.Clone(), true
}

func (s *Store) LoadCache(ctx context.Context) (int, error) {
	s.loadCold(ctx)
	rows, err := s.cache.LoadAll(ctx)
	if err != nil {
		return 0, err
	}
	type restored struct {
		key string
		q   Quota
	}
	var keep []restored
	var retired []string
	now := clock()
	for _, row := range rows {
		if IsRetiredAgyQuotaKey(row.Key) {
			retired = append(retired, row.Key)
			continue
		}
		var q Quota
		if err := json.Unmarshal([]byte(row.QuotaJSON), &q); err != nil {
			slog.Warn("ignoring an invalid cached quota", "key", row.Key, "error", err)
			continue
		}
		if LimitHitExpired(q.LimitHit, now) {
			q.LimitHit = nil
		}
		if strings.TrimSpace(row.UpdatedAt) != "" {
			q.UpdatedAt = row.UpdatedAt
		}
		dropUnparseableResets(&q, row.Key)
		s.applyClaudeQuotaRules(row.Key, &q)
		q.Host = LocalHost
		if h, _, ok := strings.Cut(row.Key, "/"); ok {
			q.Host = h
		}
		keep = append(keep, restored{row.Key, q})
	}
	s.mu.Lock()
	for _, k := range retired {
		delete(s.quotas, k)
		delete(s.stale, k)
	}
	for _, r := range keep {
		s.quotas[r.key] = r.q
		s.stale[r.key] = struct{}{}
	}
	s.mu.Unlock()
	for _, k := range retired {
		s.deleteCache(k)
	}
	return len(keep), nil
}

func (s *Store) Readings() (map[string]Quota, map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := make(map[string]Quota, len(s.quotas))
	for k, v := range s.quotas {
		q[k] = v.Clone()
	}
	stale := make(map[string]bool, len(s.stale))
	for k := range s.stale {
		stale[k] = true
	}
	return q, stale
}

func (s *Store) Snapshot(hosts []string) map[string]any {
	q, stale := s.Readings()
	now := clock()
	flag := func(key string, x Quota) bool { return ReadingIsStale(&x, stale[key], now) }
	m := map[string]any{}
	for _, h := range hosts {
		for _, k := range KINDS {
			key := QuotaKey(h, k)
			if v, ok := q[key]; ok {
				val, _ := s.valueWithRatio(key, v, flag(key, v))
				m[key] = val
			} else {
				m[key] = nil
			}
		}
	}
	for k, v := range q {
		orphan := strings.Contains(k, "/")
		if orphan {
			h, _ := HostOfKey(k, hosts)
			orphan = h == LocalHost
		}
		if !orphan {
			val, _ := s.valueWithRatio(k, v, flag(k, v))
			m[k] = val
		}
	}
	return map[string]any{"kinds": m}
}
