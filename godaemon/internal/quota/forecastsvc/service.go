package forecastsvc

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
)

const (
	CacheTTL       = 60 * time.Second
	historyShort   = forecast.DefaultLookback + 2*quota.FiveHourLen
	historyLong    = 3 * quota.SevenDayLen
	refetchOverlap = time.Hour
	routeWait      = 15 * time.Millisecond
	queryTimeout   = 30 * time.Second
	sampleLayout   = "2006-01-02T15:04:05.000Z"

	reasonHistory = "history_unavailable"
	reasonLoading = "history_loading"
	reasonLimit   = "limit_hit"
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

type Service struct {
	Readings func() (map[string]quota.Quota, map[string]bool)
	Samples  func(ctx context.Context, since time.Time) ([]quota.HistorySample, error)
	Now      func() time.Time
	Wait     time.Duration

	mu      sync.Mutex
	rows    map[string]map[rowID]quota.HistorySample
	streams map[string]map[string]*forecast.LogicalStream
	fetched time.Time
	loading chan struct{}
	failed  bool
	results map[string]cached
}

func (s *Service) Annotate(ctx context.Context, snap map[string]any) {
	kinds, _ := snap["kinds"].(map[string]any)
	if len(kinds) == 0 {
		return
	}
	readings, _ := s.Readings()
	now := s.Now().UTC()
	groups := groupByAccount(readings)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.results == nil {
		s.rows = map[string]map[rowID]quota.HistorySample{}
		s.results = map[string]cached{}
		s.streams = map[string]map[string]*forecast.LogicalStream{}
	}
	prints := map[string]string{}
	for id, keys := range groups {
		prints[id] = fingerprint(keys, readings, now)
	}
	due := func() []string {
		var out []string
		for id := range groups {
			old, ok := s.results[id]
			if !ok || old.print != prints[id] || now.Sub(old.at) >= CacheTTL || now.Before(old.at) {
				out = append(out, id)
			}
		}
		return out
	}
	if len(due()) > 0 {
		done := s.startLoad(ctx, now)
		s.mu.Unlock()
		s.await(done)
		s.mu.Lock()
	}
	noHistory := ""
	switch {
	case s.failed:
		noHistory = reasonHistory
	case s.fetched.IsZero():
		noHistory = reasonLoading
	}
	for _, id := range due() {
		res := cached{print: prints[id], at: now, views: s.evaluate(groups[id], readings, now, noHistory)}
		if noHistory != "" {
			res.print = ""
		}
		s.results[id] = res
	}
	for id, keys := range groups {
		res := s.results[id]
		for _, key := range keys {
			if cell, ok := kinds[key].(map[string]any); ok {
				attach(cell, readings[key], res, now)
			}
		}
	}
}

func attach(cell map[string]any, q quota.Quota, res cached, now time.Time) {
	pools := map[string]PoolSummary{}
	covers := map[string]float64{}
	for _, w := range windows {
		v, ok := res.views[w.name]
		if !ok {
			continue
		}
		mine := w.get(&q) != nil
		if !mine && !v.LimitHit {
			continue
		}
		if v.ReadingAge != nil {
			age := *v.ReadingAge + int64(now.Sub(res.at)/time.Second)
			v.ReadingAge = &age
		}
		if win, ok := cell[w.name].(map[string]any); ok {
			win["forecast"] = v
		}
		old, had := pools[w.pool]
		cover := math.Inf(1)
		if v.Cover != nil {
			cover = *v.Cover
		}
		worse := !had || rank(v.Verdict, v.LimitHit) > rank(old.Verdict, old.LimitHit)
		if worse || rank(v.Verdict, v.LimitHit) == rank(old.Verdict, old.LimitHit) && cover < covers[w.pool] {
			covers[w.pool] = cover
			pools[w.pool] = PoolSummary{Verdict: v.Verdict, Window: w.name, LimitHit: v.LimitHit, Provisional: v.Provisional}
		}
	}
	if len(pools) > 0 {
		cell["forecast"] = pools
	}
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

func groupByAccount(readings map[string]quota.Quota) map[string][]string {
	out := map[string][]string{}
	for key, q := range readings {
		id := "key\x00" + key
		if q.Account != nil && strings.TrimSpace(*q.Account) != "" {
			_, base := forecast.AccountBase(key)
			kind, _, _ := strings.Cut(base, ":")
			id = "account\x00" + kind + "\x00" + strings.TrimSpace(*q.Account)
		}
		out[id] = append(out[id], key)
	}
	for _, keys := range out {
		slices.Sort(keys)
	}
	return out
}

func fingerprint(keys []string, readings map[string]quota.Quota, now time.Time) string {
	var b strings.Builder
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	for _, key := range keys {
		q := readings[key]
		fmt.Fprintf(&b, "%s|%s", key, q.UpdatedAt)
		for _, w := range windows {
			if x := w.get(&q); x != nil {
				fmt.Fprintf(&b, "|%s:%g:%s:%s", w.name, x.UsedPct, str(x.ResetsAt), str(x.ObservedAt))
			}
		}
		if h := q.LimitHit; h != nil {
			fmt.Fprintf(&b, "|hit:%s:%s:%s:%t", h.At, str(h.Bucket), str(h.Until), quota.LimitHitExpired(h, now))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (s *Service) startLoad(ctx context.Context, now time.Time) <-chan struct{} {
	if s.loading != nil {
		return s.loading
	}
	done := make(chan struct{})
	s.loading = done
	horizon := now.Add(-historyLong)
	since := horizon
	if !s.fetched.IsZero() && s.fetched.Add(-refetchOverlap).After(horizon) {
		since = s.fetched.Add(-refetchOverlap)
	}
	go func() {
		defer gosafe.Recover("forecastsvc.Service.startLoad")
		defer close(done)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queryTimeout)
		defer cancel()
		rows, err := s.Samples(ctx, since)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.loading = nil
		s.failed = err != nil
		if err != nil {
			slog.Warn("quota forecast: cannot read the samples", "error", err)
			return
		}
		s.merge(rows, horizon, now)
	}()
	return done
}

func (s *Service) await(done <-chan struct{}) {
	wait := s.Wait
	if wait <= 0 {
		wait = routeWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (s *Service) merge(rows []quota.HistorySample, horizon, now time.Time) {
	changed := map[string]bool{}
	for _, r := range rows {
		if s.rows[r.Key] == nil {
			s.rows[r.Key] = map[rowID]quota.HistorySample{}
		}
		id := rowID{r.Pool, r.At}
		if old, ok := s.rows[r.Key][id]; !ok || old != r {
			s.rows[r.Key][id] = r
			changed[r.Key] = true
		}
	}
	for key := range changed {
		s.parse(key, horizon)
	}
	s.fetched = now
}

func (s *Service) parse(key string, horizon time.Time) {
	rows := make([]quota.HistorySample, 0, len(s.rows[key]))
	oldest := horizon.UTC().Format(sampleLayout)
	for id, r := range s.rows[key] {
		if id.at < oldest {
			delete(s.rows[key], id)
			continue
		}
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b quota.HistorySample) int { return strings.Compare(a.At, b.At) })
	s.streams[key] = forecast.ExtractHistorySamples(rows)
}

func (s *Service) evaluate(keys []string, readings map[string]quota.Quota, now time.Time, noHistory string) map[string]View {
	out := map[string]View{}
	for _, w := range windows {
		var live []forecast.Sample
		present, hit := false, false
		for _, key := range keys {
			q := readings[key]
			if h := q.LimitHit; h != nil && !quota.LimitHitExpired(h, now) && hitCovers(h.Bucket, w.name) {
				if h.Bucket != nil || w.get(&q) != nil {
					hit = true
				}
			}
			x := w.get(&q)
			if x == nil {
				continue
			}
			present = true
			if sample, ok := liveSample(key, q, x, now); ok {
				live = append(live, sample)
			}
		}
		if !present && !hit {
			continue
		}
		class := forecast.PoolClassForLogical(w.logical)
		var samples []forecast.Sample
		oldest := now.Add(-historyLong)
		if class == forecast.Pool5h {
			oldest = now.Add(-historyShort)
		}
		for _, key := range keys {
			if st := s.streams[key][w.logical]; st != nil {
				from, _ := slices.BinarySearchFunc(st.Samples, oldest, func(x forecast.Sample, t time.Time) int { return x.At.Compare(t) })
				samples = append(samples, st.Samples[from:]...)
			}
		}
		samples = slices.DeleteFunc(samples, func(x forecast.Sample) bool {
			return slices.ContainsFunc(live, func(l forecast.Sample) bool { return l.Source == x.Source && !x.At.Before(l.At) })
		})
		samples = append(samples, live...)
		r := forecast.Evaluate(samples, now, forecast.DefaultConfig(class), hit)
		out[w.name] = view(r, noHistory)
	}
	return out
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

func view(r forecast.Reading, noHistory string) View {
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
	if noHistory != "" {
		if !v.LimitHit {
			v.Verdict, v.Reason = forecast.VerdictUnknown, noHistory
		}
		return v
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
