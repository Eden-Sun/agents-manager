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
	print  string
	at     time.Time
	views  map[string]View
	broken bool
}

type state struct {
	rows     map[string]map[rowID]quota.HistorySample
	streams  map[string]map[string]*forecast.LogicalStream
	results  map[string]cached
	fetched  time.Time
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
		select {
		case <-s.start(ctx, inputs, now):
			st = s.state()
		case <-timer.C:
			st = s.state()
			break wait
		}
	}

	for _, in := range inputs {
		res, ok := st.results[in.key]
		switch {
		case !st.failedAt.IsZero():
			res = cached{at: now, views: s.evaluate(nil, in, now, reasonHistory)}
		case !ok || !res.current(in.print, now):
			res = cached{at: now, views: s.evaluate(nil, in, now, reasonLoading)}
		}
		attach(kinds[in.key].(map[string]any), in.q, res, now)
	}
}

func (s *Service) state() *state {
	if st := s.current.Load(); st != nil {
		return st
	}
	return &state{}
}

func (st *state) blocked(now time.Time) bool {
	return !st.failedAt.IsZero() && now.Sub(st.failedAt) >= 0 && now.Sub(st.failedAt) < retryAfter
}

func (c cached) current(print string, now time.Time) bool {
	age := now.Sub(c.at)
	return age >= 0 && age < CacheTTL && (c.broken || c.print == print)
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

func (s *Service) start(ctx context.Context, inputs []input, now time.Time) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil {
		return s.job
	}
	done := make(chan struct{})
	s.job = done
	go func() {
		defer gosafe.Recover("forecastsvc.Service.start")
		ok := false
		defer func() {
			if !ok {
				s.fail(now)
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
	return done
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
	var wg sync.WaitGroup
	for i, in := range due {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer gosafe.Recover("forecastsvc.Service.run")
			views := s.evaluate(next.streams[in.key], in, now, "")
			broken := false
			for _, v := range views {
				broken = broken || v.Reason == reasonBroken
			}
			results[i] = cached{print: in.print, at: now, views: views, broken: broken}
		}()
	}
	wg.Wait()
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
	next := &state{rows: maps.Clone(prev.rows), streams: maps.Clone(prev.streams), results: prev.results}
	if next.rows == nil {
		next.rows = map[string]map[rowID]quota.HistorySample{}
		next.streams = map[string]map[string]*forecast.LogicalStream{}
	}
	changed := map[string]bool{}
	for _, r := range rows {
		id := rowID{r.Pool, r.At}
		if old, ok := next.rows[r.Key][id]; ok && old == r {
			continue
		}
		if !changed[r.Key] {
			changed[r.Key] = true
			next.rows[r.Key] = maps.Clone(next.rows[r.Key])
			if next.rows[r.Key] == nil {
				next.rows[r.Key] = map[rowID]quota.HistorySample{}
			}
		}
		next.rows[r.Key][id] = r
	}
	oldest := horizon.UTC().Format(sampleLayout)
	for key := range changed {
		kept := make([]quota.HistorySample, 0, len(next.rows[key]))
		for id, r := range next.rows[key] {
			if id.at < oldest {
				delete(next.rows[key], id)
				continue
			}
			kept = append(kept, r)
		}
		slices.SortFunc(kept, func(a, b quota.HistorySample) int { return strings.Compare(a.At, b.At) })
		next.streams[key] = forecast.ExtractHistorySamples(kept)
	}
	return next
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
		if w.get(&q) == nil && !v.LimitHit {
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
	fmt.Fprintf(&b, "%s|%s|%t|%t", key, q.UpdatedAt, stale, quota.ReadingIsStale(&q, stale, now))
	for _, w := range windows {
		if x := w.get(&q); x != nil {
			fmt.Fprintf(&b, "|%s:%g:%s:%s", w.name, x.UsedPct, str(x.ResetsAt), str(x.ObservedAt))
		}
	}
	if h := q.LimitHit; h != nil {
		fmt.Fprintf(&b, "|hit:%s:%s:%s:%t", h.At, str(h.Bucket), str(h.Until), quota.LimitHitExpired(h, now))
	}
	return b.String()
}

func (s *Service) evaluate(streams map[string]*forecast.LogicalStream, in input, now time.Time, noHistory string) map[string]View {
	out := map[string]View{}
	q := in.q
	for _, w := range windows {
		h := q.LimitHit
		hit := h != nil && !quota.LimitHitExpired(h, now) && hitCovers(h.Bucket, w.name) && (h.Bucket != nil || w.get(&q) != nil)
		if w.get(&q) == nil && !hit {
			continue
		}
		out[w.name] = s.window(w, streams, in, now, hit, noHistory)
	}
	return out
}

func (s *Service) window(w windowSpec, streams map[string]*forecast.LogicalStream, in input, now time.Time, hit bool, noHistory string) (v View) {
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
	var live []forecast.Sample
	if x := w.get(&in.q); x != nil {
		if sample, ok := liveSample(in.key, in.q, x, now); ok {
			live = append(live, sample)
			samples = slices.DeleteFunc(samples, func(x forecast.Sample) bool { return !x.At.Before(sample.At) })
		}
	}
	stored := len(samples)
	samples = append(samples, live...)
	from := sinceAnotherLogin(samples, class)
	samples = samples[from:]
	var history time.Duration
	if from < stored {
		history = now.Sub(samples[0].At)
	}
	evaluate := s.Evaluate
	if evaluate == nil {
		evaluate = forecast.Evaluate
	}
	r := evaluate(samples, now, forecast.DefaultConfig(class), hit)
	v = view(r)
	switch {
	case v.LimitHit:
	case in.stale:
		v.unknown(reasonStale)
	case v.Verdict == forecast.VerdictAmple && quota.ReadingIsStale(&in.q, false, now):
		v.unknown(reasonStale)
	case v.Verdict == forecast.VerdictShort && v.LeftPct != nil && *v.LeftPct < forecast.CriticalLeftPct:
	case noHistory != "":
		v.unknown(noHistory)
	case r.Unstarted && len(live) > 0:
	case history < minHistory && v.Verdict != forecast.VerdictUnknown:
		v.unknown(reasonShort)
	}
	return v
}

func (v *View) unknown(reason string) {
	v.Verdict, v.Reason = forecast.VerdictUnknown, reason
	v.NeedPct, v.Cover, v.RunoutHours = nil, nil, nil
}

func sinceAnotherLogin(samples []forecast.Sample, class forecast.PoolClass) int {
	from := 0
	for i := 1; i < len(samples); i++ {
		prev, cur := samples[i-1], samples[i]
		if !prev.ResetsAt.IsZero() && !cur.At.Before(prev.ResetsAt.Add(-forecast.ResetStepJitter)) {
			continue
		}
		dropped := prev.Used-cur.Used > forecast.DropWobblePct
		idle := prev.Used == 0 && (prev.ResetsAt.IsZero() || prev.ResetsAt.Sub(prev.At) >= class.DefaultLen()-quotaratio.Slack)
		moved := !idle && !prev.ResetsAt.IsZero() && !cur.ResetsAt.IsZero() &&
			!quotaratio.SameWindow(prev.ResetsAt, cur.ResetsAt) && cur.ResetsAt.Sub(prev.ResetsAt).Abs() > forecast.ResetStepJitter
		if dropped || moved {
			from = i
		}
	}
	return from
}

func liveSample(key string, q quota.Quota, w *quota.Window, now time.Time) (forecast.Sample, bool) {
	raw := q.UpdatedAt
	if w.ObservedAt != nil {
		raw = *w.ObservedAt
	}
	at, ok := quota.ParseUTC(raw)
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
