package forecastsvc

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

const (
	CacheTTL       = 60 * time.Second
	historyShort   = forecast.DefaultLookback + 2*quota.FiveHourLen
	historyLong    = 3 * quota.SevenDayLen
	refetchOverlap = time.Hour
	routeWait      = 15 * time.Millisecond
	retryAfter     = time.Minute
	minHistory     = time.Hour
	queryTimeout   = 30 * time.Second
	pruneEvery     = time.Hour
	memoryMaxAge   = 6 * time.Hour
	sampleLayout   = "2006-01-02T15:04:05.000Z"

	reasonHistory = "history_unavailable"
	reasonLoading = "history_loading"
	reasonLimit   = "limit_hit"
	reasonShort   = "too_little_history"
	reasonBroken  = "forecast_failed"
	reasonStale   = "stale"

	windowUnknown = "unknown"
)

const (
	winFive      = "five_hour"
	winSeven     = "seven_day"
	winFable     = "fable"
	winArgon     = "argon_weekly"
	winGPTFive   = "claude_gpt_five_hour"
	winGPTWeekly = "claude_gpt_weekly"
)

type windowSpec struct {
	name    string
	pool    string
	logical string
	get     func(*quota.Quota) *quota.Window
}

var windows = []windowSpec{
	{winFive, "main", forecast.LogicalFiveHour, func(q *quota.Quota) *quota.Window { return q.FiveHour }},
	{winSeven, "main", forecast.LogicalSevenDay, func(q *quota.Quota) *quota.Window { return q.SevenDay }},
	{winFable, "fable", forecast.LogicalFable, func(q *quota.Quota) *quota.Window { return q.Fable }},
	{winArgon, "argon", winArgon, func(q *quota.Quota) *quota.Window { return q.ArgonWeekly }},
	{winGPTFive, "claude_gpt", forecast.LogicalClaudeGPTFiveHour, func(q *quota.Quota) *quota.Window { return q.ClaudeGPTFiveHour }},
	{winGPTWeekly, "claude_gpt", forecast.LogicalClaudeGPTSevenDay, func(q *quota.Quota) *quota.Window { return q.ClaudeGPTWeekly }},
}

type View struct {
	Verdict       forecast.Verdict `json:"verdict"`
	Reason        string           `json:"reason,omitempty"`
	LimitHit      bool             `json:"limit_hit,omitempty"`
	Provisional   bool             `json:"provisional,omitempty"`
	LeftPct       *float64         `json:"left_pct,omitempty"`
	HoursToReset  *float64         `json:"hours_to_reset,omitempty"`
	NeedPct       *float64         `json:"need_pct,omitempty"`
	Cover         *float64         `json:"cover,omitempty"`
	RunoutHours   *float64         `json:"runout_hours,omitempty"`
	HistoryHours  *float64         `json:"history_hours,omitempty"`
	ClosedWindows *int             `json:"closed_windows,omitempty"`
	ReadingAge    *int64           `json:"reading_age_secs,omitempty"`
}

type PoolSummary struct {
	Verdict     forecast.Verdict `json:"verdict"`
	Window      string           `json:"window"`
	LimitHit    bool             `json:"limit_hit,omitempty"`
	Provisional bool             `json:"provisional,omitempty"`
}

type rowID struct{ pool, at string }

type cached struct {
	print string
	at    time.Time
	views map[string]View
}

type state struct {
	rows     map[string]map[rowID]quota.HistorySample
	streams  map[string]map[string]*forecast.LogicalStream
	newest   map[string]string
	results  map[string]cached
	fetched  time.Time
	pruned   time.Time
	failedAt time.Time
}

type input struct {
	key   string
	q     quota.Quota
	stale bool
	print string
}

type Service struct {
	Readings func() (map[string]quota.Quota, map[string]bool)
	Samples  func(ctx context.Context, since time.Time) ([]quota.HistorySample, error)
	Now      func() time.Time
	Wait     time.Duration
	Evaluate func([]forecast.Sample, time.Time, forecast.Config, bool) forecast.Reading

	current atomic.Pointer[state]
	mu      sync.Mutex
	job     chan struct{}
}

func (s *Service) Annotate(ctx context.Context, snap map[string]any) {
	defer gosafe.Recover("forecastsvc.Service.Annotate")
	wait := s.Wait
	if wait <= 0 {
		wait = routeWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	kinds, _ := snap["kinds"].(map[string]any)
	if len(kinds) == 0 {
		return
	}
	readings, flagged := s.Readings()
	now := s.Now().UTC()
	inputs := make([]input, 0, len(readings))
	for key, q := range readings {
		if _, shown := kinds[key].(map[string]any); shown {
			inputs = append(inputs, input{key: key, q: q, stale: flagged[key], print: fingerprint(key, q, flagged[key], now)})
		}
	}

	st := s.state()
wait:
	for !st.blocked(now) && len(st.due(inputs, now)) > 0 {
		done, ok := s.start(ctx, inputs, now)
		if !ok {
			st = s.state()
			break
		}
		select {
		case <-done:
			st = s.state()
		case <-timer.C:
			st = s.state()
			break wait
		}
	}

	results := make([]cached, len(inputs))
	var missing []int
	for i, in := range inputs {
		res, ok := st.results[in.key]
		if !ok || !res.current(in.print, now) {
			missing = append(missing, i)
		}
		results[i] = res
	}
	parallel(len(missing), func(n int) {
		i := missing[n]
		in := inputs[i]
		history := st.streams[in.key]
		noHistory, ifEmpty := "", ""
		if !st.failedAt.IsZero() {
			ifEmpty = reasonHistory
		}
		expired := !st.fetched.IsZero() && now.Sub(st.fetched) > memoryMaxAge
		if expired {
			history = nil
		}
		if expired || st.fetched.IsZero() {
			noHistory = reasonLoading
			if ifEmpty != "" {
				noHistory = ifEmpty
			}
		}
		results[i] = cached{at: now, views: s.evaluate(history, in, now, noHistory, ifEmpty)}
	})
	for i, in := range inputs {
		attach(kinds[in.key].(map[string]any), in.q, results[i], now)
	}
}

func parallel(n int, f func(int)) {
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer gosafe.Recover("forecastsvc.parallel")
			f(i)
		}()
	}
	wg.Wait()
}

func (s *Service) state() *state {
	if st := s.current.Load(); st != nil {
		return st
	}
	return &state{}
}

func (st *state) blocked(now time.Time) bool {
	return !st.failedAt.IsZero() && now.Sub(st.failedAt).Abs() < retryAfter
}

func (c cached) current(print string, now time.Time) bool {
	age := now.Sub(c.at)
	return age >= 0 && age < CacheTTL && c.print == print
}

func (st *state) due(inputs []input, now time.Time) []input {
	var out []input
	for _, in := range inputs {
		if res, ok := st.results[in.key]; !st.failedAt.IsZero() || !ok || !res.current(in.print, now) {
			out = append(out, in)
		}
	}
	return out
}

func (s *Service) start(ctx context.Context, inputs []input, now time.Time) (<-chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil {
		return s.job, true
	}
	if s.state().blocked(s.Now().UTC()) {
		return nil, false
	}
	done := make(chan struct{})
	s.job = done
	go func() {
		defer gosafe.Recover("forecastsvc.Service.start")
		ok := false
		defer func() {
			if !ok {
				s.fail(s.Now().UTC())
			}
			s.mu.Lock()
			s.job = nil
			s.mu.Unlock()
			close(done)
		}()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queryTimeout)
		defer cancel()
		ok = s.run(ctx, inputs, now)
	}()
	return done, true
}

func (s *Service) fail(now time.Time) {
	next := *s.state()
	next.failedAt = now
	s.current.Store(&next)
}

func (s *Service) run(ctx context.Context, inputs []input, now time.Time) bool {
	prev := s.state()
	horizon := now.Add(-historyLong)
	since := horizon
	if !prev.fetched.IsZero() && prev.fetched.Add(-refetchOverlap).After(horizon) {
		since = prev.fetched.Add(-refetchOverlap)
	}
	rows, err := s.Samples(ctx, since)
	if err != nil {
		slog.Warn("quota forecast: cannot read the samples", "error", err)
		return false
	}
	next := merged(prev, rows, horizon)
	next.fetched = now
	s.current.Store(next)

	due := next.due(inputs, now)
	results := make([]cached, len(due))
	parallel(len(due), func(i int) {
		in := due[i]
		results[i] = cached{print: in.print, at: now, views: s.evaluate(next.streams[in.key], in, now, "", "")}
	})
	done := *next
	done.results = maps.Clone(next.results)
	if done.results == nil {
		done.results = map[string]cached{}
	}
	for i, in := range due {
		done.results[in.key] = results[i]
	}
	s.current.Store(&done)
	return true
}

func merged(prev *state, rows []quota.HistorySample, horizon time.Time) *state {
	next := &state{rows: prev.rows, streams: maps.Clone(prev.streams), newest: maps.Clone(prev.newest), results: prev.results, pruned: prev.pruned}
	if next.rows == nil {
		next.rows = map[string]map[rowID]quota.HistorySample{}
		next.streams = map[string]map[string]*forecast.LogicalStream{}
		next.newest = map[string]string{}
	}
	pending := map[string]map[rowID]quota.HistorySample{}
	added := map[string][]quota.HistorySample{}
	rebuild := map[string]bool{}
	for _, r := range rows {
		id := rowID{r.Pool, r.At}
		old, had := next.rows[r.Key][id]
		if had && old == r {
			continue
		}
		if pending[r.Key] == nil {
			pending[r.Key] = map[rowID]quota.HistorySample{}
		}
		pending[r.Key][id] = r
		rebuild[r.Key] = rebuild[r.Key] || had || r.At < next.newest[r.Key]
		added[r.Key] = append(added[r.Key], r)
	}
	prune := horizon.Sub(next.pruned) >= pruneEvery
	oldest := horizon.UTC().Format(sampleLayout)
	if prune {
		for key, held := range next.streams {
			if trimmed := appended(held, nil, horizon); len(trimmed) > 0 {
				next.streams[key] = trimmed
			} else {
				delete(next.streams, key)
			}
		}
		next.pruned = horizon
	}
	for key, fresh := range added {
		kept := next.streams[key]
		if rebuild[key] {
			all := maps.Clone(next.rows[key])
			if all == nil {
				all = map[rowID]quota.HistorySample{}
			}
			maps.Copy(all, pending[key])
			maps.DeleteFunc(all, func(id rowID, _ quota.HistorySample) bool { return prune && id.at < oldest })
			kept, fresh = nil, slices.Collect(maps.Values(all))
		}
		slices.SortFunc(fresh, func(a, b quota.HistorySample) int { return strings.Compare(a.At, b.At) })
		next.streams[key] = appended(kept, forecast.ExtractHistorySamples(fresh), horizon)
		if len(fresh) > 0 {
			next.newest[key] = max(next.newest[key], fresh[len(fresh)-1].At)
		}
	}
	for key, held := range pending {
		if next.rows[key] == nil {
			next.rows[key] = map[rowID]quota.HistorySample{}
		}
		maps.Copy(next.rows[key], held)
	}
	if prune {
		for _, held := range next.rows {
			maps.DeleteFunc(held, func(id rowID, _ quota.HistorySample) bool { return id.at < oldest })
		}
	}
	return next
}

func appended(kept, fresh map[string]*forecast.LogicalStream, horizon time.Time) map[string]*forecast.LogicalStream {
	out := maps.Clone(fresh)
	if out == nil {
		out = map[string]*forecast.LogicalStream{}
	}
	for logical, st := range kept {
		from, _ := slices.BinarySearchFunc(st.Samples, horizon, func(x forecast.Sample, t time.Time) int { return x.At.Compare(t) })
		samples := st.Samples[from:]
		if add := fresh[logical]; add != nil {
			samples = append(samples, add.Samples...)
		}
		if len(samples) == 0 {
			continue
		}
		out[logical] = &forecast.LogicalStream{Pool: st.Pool, Class: st.Class, Samples: samples}
	}
	return out
}

func attach(cell map[string]any, q quota.Quota, res cached, now time.Time) {
	pools := map[string]PoolSummary{}
	covers := map[string]float64{}
	limited := false
	for _, w := range windows {
		v, ok := res.views[w.name]
		if !ok {
			continue
		}
		if v.ReadingAge != nil {
			age := *v.ReadingAge + int64(now.Sub(res.at)/time.Second)
			v.ReadingAge = &age
		}
		if win, ok := cell[w.name].(map[string]any); ok {
			win["forecast"] = v
		}
		limited = limited || v.LimitHit
		old, had := pools[w.pool]
		worse := !had || rank(v.Verdict, v.LimitHit) > rank(old.Verdict, old.LimitHit)
		if worse || rank(v.Verdict, v.LimitHit) == rank(old.Verdict, old.LimitHit) && tightness(v) < covers[w.pool] {
			covers[w.pool] = tightness(v)
			pools[w.pool] = PoolSummary{Verdict: v.Verdict, Window: w.name, LimitHit: v.LimitHit, Provisional: v.Provisional}
		}
	}
	if h := q.LimitHit; h != nil && !limited && !quota.LimitHitExpired(h, now) {
		pools["main"] = PoolSummary{Verdict: forecast.VerdictShort, Window: windowUnknown, LimitHit: true}
	}
	if len(pools) > 0 {
		cell["forecast"] = pools
	}
}

func tightness(v View) float64 {
	switch {
	case v.LeftPct != nil && *v.LeftPct < forecast.CriticalLeftPct:
		return 0
	case v.Cover != nil:
		return *v.Cover
	}
	return math.Inf(1)
}

func rank(v forecast.Verdict, limitHit bool) int {
	switch {
	case limitHit:
		return 4
	case v == forecast.VerdictShort:
		return 3
	case v == forecast.VerdictWatch:
		return 2
	case v == forecast.VerdictAmple:
		return 0
	}
	return 1
}

func fingerprint(key string, q quota.Quota, stale bool, now time.Time) string {
	var b strings.Builder
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	fmt.Fprintf(&b, "%s|%s|%t", key, q.UpdatedAt, stale)
	for _, w := range windows {
		if x := w.get(&q); x != nil {
			fmt.Fprintf(&b, "|%s:%g:%s:%s:%t", w.name, x.UsedPct, str(x.ResetsAt), str(x.ObservedAt), oldReading(q, x, now))
		}
	}
	if h := q.LimitHit; h != nil {
		fmt.Fprintf(&b, "|hit:%s:%s:%s:%t", h.At, str(h.Bucket), str(h.Until), quota.LimitHitExpired(h, now))
	}
	return b.String()
}

func (s *Service) evaluate(streams map[string]*forecast.LogicalStream, in input, now time.Time, noHistory, ifEmpty string) map[string]View {
	out := map[string]View{}
	q := in.q
	for _, w := range windows {
		h := q.LimitHit
		hit := h != nil && !quota.LimitHitExpired(h, now) && hitCovers(h.Bucket, w.name) && (h.Bucket != nil || w.get(&q) != nil)
		if w.get(&q) == nil && !hit {
			continue
		}
		out[w.name] = s.window(w, streams, in, now, hit, noHistory, ifEmpty)
	}
	return out
}

func (s *Service) window(w windowSpec, streams map[string]*forecast.LogicalStream, in input, now time.Time, hit bool, noHistory, ifEmpty string) (v View) {
	broken := View{Verdict: forecast.VerdictUnknown, Reason: reasonBroken}
	if hit {
		broken = View{Verdict: forecast.VerdictShort, Reason: reasonLimit, LimitHit: true}
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("quota forecast: evaluation panicked", "key", in.key, "window", w.name, "panic", r)
			v = broken
		}
	}()
	class := forecast.PoolClassForLogical(w.logical)
	oldest := now.Add(-historyLong)
	if class == forecast.Pool5h {
		oldest = now.Add(-historyShort)
	}
	var samples []forecast.Sample
	if st := streams[w.logical]; st != nil {
		from, _ := slices.BinarySearchFunc(st.Samples, oldest, func(x forecast.Sample, t time.Time) int { return x.At.Compare(t) })
		samples = slices.Clone(st.Samples[from:])
	}
	if noHistory == "" && len(samples) == 0 {
		noHistory = ifEmpty
	}
	var live []forecast.Sample
	old := false
	if x := w.get(&in.q); x != nil {
		old = oldReading(in.q, x, now)
		if sample, ok := liveSample(in.key, in.q, x, now); ok {
			live = append(live, sample)
			samples = slices.DeleteFunc(samples, func(x forecast.Sample) bool { return !x.At.Before(sample.At) })
		}
	}
	stored := len(samples)
	samples = append(samples, live...)
	from := sinceAnotherLogin(samples, class)
	samples = samples[from:]
	judged := from < stored && now.Sub(samples[0].At) >= minHistory &&
		(stored-from >= 2 || len(live) > 0 && sameReset(samples[0], live[0]))
	evaluate := s.Evaluate
	if evaluate == nil {
		evaluate = forecast.Evaluate
	}
	r := evaluate(samples, now, forecast.DefaultConfig(class), hit)
	v = view(r)
	if r.Reason == "missing_reset" && r.RemainingPct < forecast.CriticalLeftPct {
		v.Verdict, v.Reason = forecast.VerdictShort, "remaining_under_2"
	}
	switch {
	case v.LimitHit:
	case in.stale:
		v.unknown(reasonStale)
	case v.Verdict == forecast.VerdictAmple && old:
		v.unknown(reasonStale)
	case v.Verdict == forecast.VerdictShort && v.LeftPct != nil && *v.LeftPct < forecast.CriticalLeftPct:
	case noHistory != "":
		v.unknown(noHistory)
	case r.Unstarted:
	case !judged && v.Verdict != forecast.VerdictUnknown:
		v.unknown(reasonShort)
	}
	return v
}

func (v *View) unknown(reason string) {
	v.Verdict, v.Reason = forecast.VerdictUnknown, reason
	v.NeedPct, v.Cover, v.RunoutHours = nil, nil, nil
}

func sameReset(a, b forecast.Sample) bool {
	return !a.ResetsAt.IsZero() && !b.ResetsAt.IsZero() && a.ResetsAt.Sub(b.ResetsAt).Abs() <= forecast.ResetStepJitter
}

func sinceAnotherLogin(samples []forecast.Sample, class forecast.PoolClass) int {
	from := 0
	for i := 1; i < len(samples); i++ {
		prev, cur := samples[i-1], samples[i]
		if !prev.ResetsAt.IsZero() && !cur.At.Before(prev.ResetsAt.Add(-forecast.ResetStepJitter)) {
			continue
		}
		idle := prev.Used == 0 && (cur.Used == 0 || prev.ResetsAt.Sub(prev.At) >= class.DefaultLen()-quotaratio.Slack)
		moved := !idle && !prev.ResetsAt.IsZero() && !cur.ResetsAt.IsZero() &&
			!quotaratio.SameWindow(prev.ResetsAt, cur.ResetsAt) && cur.ResetsAt.Sub(prev.ResetsAt).Abs() > forecast.ResetStepJitter
		if moved {
			from = i
		}
	}
	return from
}

func observedAt(q quota.Quota, w *quota.Window) (time.Time, bool) {
	raw := q.UpdatedAt
	if w.ObservedAt != nil {
		raw = *w.ObservedAt
	}
	return quota.ParseUTC(raw)
}

func oldReading(q quota.Quota, w *quota.Window, now time.Time) bool {
	at, ok := observedAt(q, w)
	return !ok || now.Sub(at) > quota.StaleAfter
}

func liveSample(key string, q quota.Quota, w *quota.Window, now time.Time) (forecast.Sample, bool) {
	at, ok := observedAt(q, w)
	if !ok {
		return forecast.Sample{}, false
	}
	if at.After(now) {
		at = now
	}
	var reset time.Time
	if w.ResetsAt != nil {
		if t, ok := quota.ParseUTC(*w.ResetsAt); ok && !t.Equal(at) {
			reset = t
		}
	}
	host, _ := forecast.AccountBase(key)
	return forecast.Sample{At: at, Used: w.UsedPct, ResetsAt: reset, Source: host}, true
}

func hitCovers(bucket *string, window string) bool {
	if bucket == nil {
		return true
	}
	switch *bucket {
	case "five_hour", quota.AgyGeminiBucket:
		return window == winFive
	case "seven_day", "opus", "sonnet", quota.AgyGeminiWeeklyBucket:
		return window == winSeven
	case "fable":
		return window == winFable
	case quota.AgyClaudeGPTBucket:
		return window == winGPTFive
	case quota.AgyClaudeGPTWeeklyBucket:
		return window == winGPTWeekly
	}
	return window == winFive || window == winSeven
}

func round(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	x := math.Round(v*100) / 100
	return &x
}

func view(r forecast.Reading) View {
	v := View{Verdict: r.Verdict, Reason: r.Reason, LimitHit: r.LimitHit, Provisional: r.Provisional}
	if r.Reason == "no_samples" {
		return v
	}
	empty := r.Reason == reasonLimit && r.SampleAge == 0 && r.RemainingPct == 0 && r.HistoryHours == 0
	age := int64(r.SampleAge / time.Second)
	if !empty {
		v.LeftPct = round(r.RemainingPct)
		v.ReadingAge = &age
	}
	if r.HoursToReset > 0 {
		v.HoursToReset = round(r.HoursToReset)
	}
	closed := r.ClosedWindows
	v.HistoryHours, v.ClosedWindows = round(r.HistoryHours), &closed
	if r.Reason == "" {
		v.NeedPct = round(r.ProjectedNeed)
		if r.Cover < forecast.MaxCover {
			v.Cover = round(r.Cover)
		}
		if r.RunoutHours > 0 {
			v.RunoutHours = round(r.RunoutHours)
		}
	}
	return v
}
