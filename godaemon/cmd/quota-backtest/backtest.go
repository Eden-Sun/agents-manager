package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

type limitHitEvent struct {
	ID               int
	Base             string
	Kind             string
	At               time.Time
	Until            time.Time
	Bucket           string
	Content          string
	Source           string
	AccountUncertain bool
}

type evalStats struct {
	Series           string  `json:"series"`
	Pool             string  `json:"pool"`
	ClosedWindows    int     `json:"closed_windows"`
	EmptyWindows     int     `json:"empty_windows"`
	CutShort         int     `json:"cut_short"`
	CutShortZero     int     `json:"cut_short_zero"`
	StartExhausted   int     `json:"start_exhausted"`
	Unfinished       int     `json:"unfinished"`
	Scored           int     `json:"scored"`
	OutcomeUncertain int     `json:"outcome_uncertain"`
	FirstAfterPoint  int     `json:"first_after_point"`
	WrongWindow      int     `json:"wrong_window"`
	AlreadyExhausted int     `json:"already_exhausted"`
	RanOut99         int     `json:"ran_out_99"`
	RealLimitHits    int     `json:"real_limit_hits"`
	UncertainHits    int     `json:"uncertain_hits"`
	RanOutAny        int     `json:"ran_out_any"`
	RanOutAmpleAny   int     `json:"ran_out_ample_any_reading"`
	Ample            int     `json:"ample"`
	Watch            int     `json:"watch"`
	Short            int     `json:"short"`
	Unknown          int     `json:"unknown"`
	AmpleRanOut      int     `json:"ample_ran_out"`
	ShortDidNot      int     `json:"short_did_not"`
	AmpleFailLo      float64 `json:"ample_fail_ci95_lo"`
	AmpleFailHi      float64 `json:"ample_fail_ci95_hi"`
	ShortFalseLo     float64 `json:"short_false_ci95_lo"`
	ShortFalseHi     float64 `json:"short_false_ci95_hi"`
}

type methodSummary struct {
	Method    string      `json:"method"`
	Point     string      `json:"point"`
	Class     string      `json:"class"`
	Rows      []evalStats `json:"rows"`
	Total     evalStats   `json:"total"`
	DaysTo100 float64     `json:"days_to_100_ample"`
}

type holdoutFold struct {
	TrainAccounts    []string  `json:"train_accounts"`
	TestAccounts     []string  `json:"test_accounts"`
	ChosenMethod     string    `json:"chosen_method"`
	TooSmallToChoose bool      `json:"too_small_to_choose"`
	Point            string    `json:"point"`
	TestTotal        evalStats `json:"test_total"`
}

type backtestReport struct {
	SpanDays         float64         `json:"span_days"`
	MergedAccounts   int             `json:"merged_accounts"`
	RawKeys          int             `json:"raw_keys"`
	LimitHitCacheCnt int             `json:"limit_hit_cache_count"`
	LimitHitMsgCnt   int             `json:"limit_hit_msg_count"`
	NoFiveHourAccts  []string        `json:"no_five_hour_accounts"`
	Summaries        []methodSummary `json:"summaries"`
	Holdout          []holdoutFold   `json:"holdout"`
}

func runBacktest(ctx context.Context, conn *sql.DB) (*backtestReport, error) {
	accAlias, cacheHits, err := loadQuotaCache(ctx, conn)
	if err != nil {
		return nil, err
	}
	rawRows, rawKeys, minAt, maxAt, err := loadSamples(ctx, conn)
	if err != nil {
		return nil, err
	}
	msgHits, err := loadLimitHitMessages(ctx, conn, minAt)
	if err != nil {
		return nil, err
	}

	canonicalBase := func(key string) string {
		_, base := forecast.AccountBase(key)
		if mapped, ok := accAlias[base]; ok && mapped != "" {
			return mapped
		}
		return base
	}

	for i := range cacheHits {
		cacheHits[i].Base = canonicalBase(cacheHits[i].Base)
	}

	byAccount := map[string][]quota.HistorySample{}
	for _, r := range rawRows {
		b := canonicalBase(r.Key)
		byAccount[b] = append(byAccount[b], r)
	}

	bases := make([]string, 0, len(byAccount))
	for b := range byAccount {
		bases = append(bases, b)
	}
	sort.Strings(bases)

	maskByBase := map[string]string{}
	kindSeq := map[string]int{}
	for _, b := range bases {
		kind, _, _ := strings.Cut(b, ":")
		kindSeq[kind]++
		maskByBase[b] = fmt.Sprintf("%s-%d", kind, kindSeq[kind])
	}

	type seriesData struct {
		masked string
		base   string
		pool   string
		class  forecast.PoolClass
		stream []forecast.Sample
	}
	var allSeries []seriesData
	streamsByBase := map[string]map[string]*forecast.LogicalStream{}
	has5h := map[string]bool{}
	for _, b := range bases {
		streams := forecast.ExtractHistorySamples(byAccount[b])
		streamsByBase[b] = streams
		pools := make([]string, 0, len(streams))
		for p := range streams {
			pools = append(pools, p)
		}
		sort.Strings(pools)
		for _, p := range pools {
			st := streams[p]
			slices.SortStableFunc(st.Samples, func(x, y forecast.Sample) int { return x.At.Compare(y.At) })
			if st.Class == forecast.Pool5h {
				has5h[maskByBase[b]] = true
			}
			allSeries = append(allSeries, seriesData{
				masked: maskByBase[b],
				base:   b,
				pool:   p,
				class:  st.Class,
				stream: st.Samples,
			})
		}
	}

	for i := range msgHits {
		if msgHits[i].AccountUncertain {
			continue
		}
		msgHits[i].Base = canonicalBase(msgHits[i].Base)
		bkt, until := resolveHitBucket(msgHits[i].Base, msgHits[i].Kind, msgHits[i].Content, msgHits[i].At, cacheHits, streamsByBase[msgHits[i].Base])
		msgHits[i].Bucket = bkt
		msgHits[i].Until = until
	}

	allHits := make([]limitHitEvent, 0, len(cacheHits)+len(msgHits))
	allHits = append(allHits, cacheHits...)
	allHits = append(allHits, msgHits...)
	for i := range allHits {
		allHits[i].ID = i + 1
	}

	hitsByBase := map[string][]limitHitEvent{}
	for _, h := range allHits {
		if h.AccountUncertain {
			for _, b := range bases {
				k, _, _ := strings.Cut(b, ":")
				if k == h.Kind {
					hitsByBase[b] = append(hitsByBase[b], h)
				}
			}
			continue
		}
		b := canonicalBase(h.Base)
		hitsByBase[b] = append(hitsByBase[b], h)
	}

	var no5h []string
	for _, b := range bases {
		m := maskByBase[b]
		if !has5h[m] {
			no5h = append(no5h, m)
		}
	}

	spanDays := maxAt.Sub(minAt).Hours() / 24.0
	if spanDays <= 0 {
		spanDays = 1
	}

	evalSeries := func(sd seriesData, method forecast.Method, frac float64, checkAllReadings bool) evalStats {
		cfg := forecast.DefaultConfig(sd.class)
		cfg.Method = method
		wins := forecast.CleanWindows(sd.stream, cfg, maxAt)
		st := evalStats{Series: sd.masked, Pool: sd.pool}
		hits := hitsByBase[sd.base]
		usedHits := map[int]bool{}

		for i, w := range wins {
			if i+1 < len(wins) && wins[i+1].FirstAt.Before(w.ResetsAt.Add(-forecast.ResetStepJitter)) {
				st.CutShort++
				if w.MaxUsed == 0 {
					st.CutShortZero++
				}
				continue
			}
			if !w.Closed {
				st.Unfinished++
				continue
			}
			if w.StartUsed >= 99.0 {
				st.StartExhausted++
				continue
			}
			if w.MaxUsed == 0 {
				st.EmptyWindows++
				continue
			}
			st.ClosedWindows++

			winLen := sd.class.DefaultLen()
			if sd.class == forecast.PoolWeekly {
				knownWins := forecast.CleanWindows(samplesUpTo(sd.stream, w.FirstAt), cfg, w.FirstAt)
				if len(knownWins) > 0 && knownWins[len(knownWins)-1].ObservedLen > 0 {
					winLen = knownWins[len(knownWins)-1].ObservedLen
				}
			}

			ranOut99 := w.MaxUsed >= 99.0
			realHit, hitUncertain, hitOutcomeUncertain := matchWindowHitOnce(hits, usedHits, w, sd.pool, winLen)
			if hitUncertain {
				st.UncertainHits++
			}
			lastGapUncertain := !ranOut99 && !realHit && w.ResetsAt.Sub(w.LastAt) > time.Hour
			if hitOutcomeUncertain || lastGapUncertain {
				st.OutcomeUncertain++
				continue
			}

			ranOut := ranOut99 || realHit
			if ranOut99 {
				st.RanOut99++
			}
			if realHit {
				st.RealLimitHits++
			}
			if ranOut {
				st.RanOutAny++
				if checkAllReadings && wasAmpleAtAnyReading(sd.stream, w, cfg, hits, sd.pool) {
					st.RanOutAmpleAny++
				}
			}

			tScore, scoreReset, afterPoint := causalScoringPoint(w, winLen, frac)
			if afterPoint {
				st.FirstAfterPoint++
				continue
			}
			prefix := samplesUpTo(sd.stream, tScore)
			latest, ok := latestSampleForTarget(prefix, tScore, scoreReset, sd.class.DefaultLen())
			if !ok {
				st.WrongWindow++
				continue
			}
			if latest.Used >= 98.0 || limitHitActiveAt(hits, tScore, sd.pool) {
				st.AlreadyExhausted++
				continue
			}

			r := forecast.Evaluate(prefix, tScore, cfg, false)
			st.Scored++
			switch r.Verdict {
			case forecast.VerdictAmple:
				st.Ample++
				if ranOut {
					st.AmpleRanOut++
				}
			case forecast.VerdictWatch:
				st.Watch++
			case forecast.VerdictShort:
				st.Short++
				if !ranOut {
					st.ShortDidNot++
				}
			case forecast.VerdictUnknown:
				st.Unknown++
			default:
				st.Unknown++
			}
		}
		st.AmpleFailLo, st.AmpleFailHi = wilson95(st.AmpleRanOut, st.Ample)
		st.ShortFalseLo, st.ShortFalseHi = wilson95(st.ShortDidNot, st.Short)
		return st
	}

	rep := &backtestReport{
		SpanDays:         spanDays,
		MergedAccounts:   len(bases),
		RawKeys:          rawKeys,
		LimitHitCacheCnt: len(cacheHits),
		LimitHitMsgCnt:   len(msgHits),
		NoFiveHourAccts:  no5h,
	}

	points := []struct {
		label string
		frac  float64
	}{{"50%", 0.50}, {"80%", 0.80}}

	methods5h := []forecast.Method{forecast.MethodHand, forecast.MethodBurstP75, forecast.MethodBurstP90}
	for _, pt := range points {
		for _, m := range methods5h {
			sum := methodSummary{Method: string(m), Point: pt.label, Class: "5h"}
			checkAny := m == forecast.MethodHand && pt.label == "50%"
			for _, sd := range allSeries {
				if sd.class != forecast.Pool5h {
					continue
				}
				st := evalSeries(sd, m, pt.frac, checkAny)
				if st.ClosedWindows > 0 || st.Unfinished > 0 || st.StartExhausted > 0 || st.CutShort > 0 {
					sum.Rows = append(sum.Rows, st)
					addStats(&sum.Total, st)
				}
			}
			finalizeTotal(&sum.Total)
			if sum.Total.Ample > 0 {
				sum.DaysTo100 = 100.0 / (float64(sum.Total.Ample) / spanDays)
			}
			rep.Summaries = append(rep.Summaries, sum)
		}

		sumW := methodSummary{Method: string(forecast.MethodHand), Point: pt.label, Class: "7d/fable"}
		for _, sd := range allSeries {
			if sd.class != forecast.PoolWeekly {
				continue
			}
			st := evalSeries(sd, forecast.MethodHand, pt.frac, false)
			if st.ClosedWindows > 0 || st.Unfinished > 0 || st.StartExhausted > 0 || st.CutShort > 0 {
				sumW.Rows = append(sumW.Rows, st)
				addStats(&sumW.Total, st)
			}
		}
		finalizeTotal(&sumW.Total)
		rep.Summaries = append(rep.Summaries, sumW)
	}

	acct5hSet := map[string]bool{}
	for _, sd := range allSeries {
		if sd.class == forecast.Pool5h {
			acct5hSet[sd.masked] = true
		}
	}
	var acct5h []string
	for a := range acct5hSet {
		acct5h = append(acct5h, a)
	}
	sort.Strings(acct5h)

	var foldA, foldB []string
	for i, a := range acct5h {
		if i%2 == 0 {
			foldA = append(foldA, a)
		} else {
			foldB = append(foldB, a)
		}
	}

	runHoldout := func(train, test []string, ptLabel string, frac float64) holdoutFold {
		trainSet := map[string]bool{}
		testSet := map[string]bool{}
		for _, a := range train {
			trainSet[a] = true
		}
		for _, a := range test {
			testSet[a] = true
		}
		totals := make(map[forecast.Method]evalStats, len(methods5h))
		for _, m := range methods5h {
			var tot evalStats
			for _, sd := range allSeries {
				if sd.class == forecast.Pool5h && trainSet[sd.masked] {
					addStats(&tot, evalSeries(sd, m, frac, false))
				}
			}
			finalizeTotal(&tot)
			totals[m] = tot
		}
		bestMethod, tooSmall := chooseHoldoutMethod(methods5h, totals)
		var testTot evalStats
		for _, sd := range allSeries {
			if sd.class == forecast.Pool5h && testSet[sd.masked] {
				addStats(&testTot, evalSeries(sd, bestMethod, frac, false))
			}
		}
		finalizeTotal(&testTot)
		if testTot.Ample < 30 {
			tooSmall = true
		}
		return holdoutFold{
			TrainAccounts:    train,
			TestAccounts:     test,
			ChosenMethod:     string(bestMethod),
			TooSmallToChoose: tooSmall,
			Point:            ptLabel,
			TestTotal:        testTot,
		}
	}

	for _, pt := range points {
		rep.Holdout = append(rep.Holdout,
			runHoldout(foldA, foldB, pt.label, pt.frac),
			runHoldout(foldB, foldA, pt.label, pt.frac),
		)
	}

	return rep, nil
}

func wasAmpleAtAnyReading(stream []forecast.Sample, w forecast.Window, cfg forecast.Config, hits []limitHitEvent, pool string) bool {
	for _, s := range w.Samples {
		if s.Used >= 98.0 || !s.At.Before(w.ResetsAt) {
			continue
		}
		prefix := samplesUpTo(stream, s.At)
		r := forecast.Evaluate(prefix, s.At, cfg, limitHitActiveAt(hits, s.At, pool))
		if r.Verdict == forecast.VerdictAmple {
			return true
		}
	}
	return false
}

func methodSimplicityRank(m forecast.Method) int {
	switch m {
	case forecast.MethodHand:
		return 0
	case forecast.MethodBurstP75:
		return 1
	case forecast.MethodBurstP90:
		return 2
	default:
		return 3
	}
}

func chooseHoldoutMethod(methods []forecast.Method, totals map[forecast.Method]evalStats) (forecast.Method, bool) {
	best := methods[0]
	for _, m := range methods[1:] {
		a := totals[m]
		b := totals[best]
		better := false
		switch {
		case a.AmpleRanOut != b.AmpleRanOut:
			better = a.AmpleRanOut < b.AmpleRanOut
		case a.ShortDidNot != b.ShortDidNot:
			better = a.ShortDidNot < b.ShortDidNot
		default:
			better = methodSimplicityRank(m) < methodSimplicityRank(best)
		}
		if better {
			best = m
		}
	}
	bestTot := totals[best]
	tooSmall := bestTot.Ample < 30
	if !tooSmall {
		for _, m := range methods {
			if m == best {
				continue
			}
			other := totals[m]
			if other.AmpleFailLo <= bestTot.AmpleFailHi && bestTot.AmpleFailLo <= other.AmpleFailHi {
				tooSmall = true
				break
			}
		}
	}
	return best, tooSmall
}

func loadQuotaCache(ctx context.Context, conn *sql.DB) (map[string]string, []limitHitEvent, error) {
	rows, err := conn.QueryContext(ctx, `SELECT key, quota_json FROM quota_cache ORDER BY key ASC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	accToBase := map[string]string{}
	alias := map[string]string{}
	var hits []limitHitEvent
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, nil, err
		}
		var q struct {
			Account  *string         `json:"account"`
			LimitHit *quota.LimitHit `json:"limit_hit"`
		}
		if err := json.Unmarshal([]byte(raw), &q); err != nil {
			continue
		}
		_, base := forecast.AccountBase(key)
		provider, _, _ := strings.Cut(base, ":")
		if q.Account != nil && strings.TrimSpace(*q.Account) != "" {
			accKey := provider + "/" + strings.TrimSpace(*q.Account)
			if prev, ok := accToBase[accKey]; ok {
				alias[base] = prev
			} else {
				accToBase[accKey] = base
			}
		}
		if q.LimitHit != nil {
			at, ok := quota.ParseUTC(q.LimitHit.At)
			if !ok {
				continue
			}
			var until time.Time
			if q.LimitHit.Until != nil {
				until, _ = quota.ParseUTC(*q.LimitHit.Until)
			}
			bkt := ""
			if q.LimitHit.Bucket != nil {
				bkt = *q.LimitHit.Bucket
			}
			hits = append(hits, limitHitEvent{Base: base, Kind: provider, At: at, Until: until, Bucket: bkt, Source: "quota_cache"})
		}
	}
	return alias, hits, rows.Err()
}

func loadSamples(ctx context.Context, conn *sql.DB) ([]quota.HistorySample, int, time.Time, time.Time, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at
		FROM quota_samples
		WHERE pool NOT LIKE 'cold:%'
		ORDER BY at ASC`)
	if err != nil {
		return nil, 0, time.Time{}, time.Time{}, err
	}
	defer rows.Close()

	var out []quota.HistorySample
	keys := map[string]bool{}
	var minAt, maxAt time.Time
	for rows.Next() {
		var s quota.HistorySample
		if err := rows.Scan(&s.Key, &s.Pool, &s.Plan, &s.FiveUsed, &s.FiveResetsAt, &s.WeekUsed, &s.WeekResetsAt, &s.At); err != nil {
			return nil, 0, time.Time{}, time.Time{}, err
		}
		keys[s.Key] = true
		if t, ok := quota.ParseUTC(s.At); ok {
			if minAt.IsZero() || t.Before(minAt) {
				minAt = t
			}
			if maxAt.IsZero() || t.After(maxAt) {
				maxAt = t
			}
		}
		out = append(out, s)
	}
	return out, len(keys), minAt, maxAt, rows.Err()
}

var (
	reTryAgainAt = regexp.MustCompile(`(?i)try again at (\d{1,2}):(\d{2})\s*(AM|PM)`)
	reResetsIn   = regexp.MustCompile(`Resets in (?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?`)
	taipeiLoc    = time.FixedZone("UTC+8", 8*3600)
)

func causalScoringPoint(w forecast.Window, winLen time.Duration, frac float64) (tScore, scoreReset time.Time, afterPoint bool) {
	if len(w.Samples) == 0 {
		return time.Time{}, time.Time{}, true
	}
	remAfter := time.Duration(float64(winLen) * (1.0 - frac))
	firstEnd := 0
	for firstEnd+1 < len(w.Samples) && w.Samples[firstEnd+1].At.Equal(w.Samples[0].At) {
		firstEnd++
	}
	if w.Samples[firstEnd].At.After(w.Samples[firstEnd].ResetsAt.Add(-remAfter)) {
		return time.Time{}, time.Time{}, true
	}
	for i := 0; i < len(w.Samples); {
		j := i
		for j+1 < len(w.Samples) && w.Samples[j+1].At.Equal(w.Samples[i].At) {
			j++
		}
		cur := w.Samples[j]
		cand := cur.ResetsAt.Add(-remAfter)
		if !cur.At.Before(cand) {
			return cur.At, cur.ResetsAt, false
		}
		if j+1 == len(w.Samples) || cand.Before(w.Samples[j+1].At) {
			return cand, cur.ResetsAt, false
		}
		i = j + 1
	}
	last := w.Samples[len(w.Samples)-1]
	return last.ResetsAt.Add(-remAfter), last.ResetsAt, false
}

func observedResetAt(stream []forecast.Sample, at time.Time, class forecast.PoolClass) (time.Time, bool) {
	prefix := samplesUpTo(stream, at)
	defaultLen := class.DefaultLen()
	for i := len(prefix) - 1; i >= 0; i-- {
		s := prefix[i]
		if s.ResetsAt.IsZero() || isZeroUnstartedSample(s, defaultLen) {
			continue
		}
		if !s.ResetsAt.After(at.Add(-quotaratio.Slack)) {
			return time.Time{}, false
		}
		return s.ResetsAt, true
	}
	return time.Time{}, false
}

func resetMatchesClock(obsReset, hitAt time.Time, hr, mn int) bool {
	for _, loc := range []*time.Location{time.UTC, taipeiLoc} {
		localObs := obsReset.In(loc)
		for dayOff := -1; dayOff <= 1; dayOff++ {
			d := localObs.AddDate(0, 0, dayOff)
			cand := time.Date(d.Year(), d.Month(), d.Day(), hr, mn, 0, 0, loc).UTC()
			if cand.Sub(obsReset).Abs() <= forecast.ResetStepJitter && !cand.Before(hitAt.Add(-quotaratio.Slack)) {
				return true
			}
		}
	}
	return false
}

func resetMatchesUntil(obsReset, until time.Time) bool {
	return quotaratio.SameWindow(obsReset, until) || obsReset.Sub(until).Abs() <= forecast.ResetStepJitter
}

func resolveHitBucket(base, kind, content string, at time.Time, cacheHits []limitHitEvent, streams map[string]*forecast.LogicalStream) (string, time.Time) {
	obsFor := func(pool string) (time.Time, bool) {
		if streams == nil {
			return time.Time{}, false
		}
		st := streams[pool]
		if st == nil {
			return time.Time{}, false
		}
		return observedResetAt(st.Samples, at, st.Class)
	}
	if kind == "codex" {
		if m := reTryAgainAt.FindStringSubmatch(content); len(m) == 4 {
			hr, _ := strconv.Atoi(m[1])
			mn, _ := strconv.Atoi(m[2])
			ampm := strings.ToUpper(m[3])
			if ampm == "AM" && hr == 12 {
				hr = 0
			} else if ampm == "PM" && hr != 12 {
				hr += 12
			}
			obs5h, ok5h := obsFor(forecast.LogicalFiveHour)
			obs7d, ok7d := obsFor(forecast.LogicalSevenDay)
			fits5h := ok5h && resetMatchesClock(obs5h, at, hr, mn)
			fits7d := ok7d && resetMatchesClock(obs7d, at, hr, mn)
			if fits5h && !fits7d {
				return "five_hour", obs5h
			}
			if fits7d && !fits5h {
				return "seven_day", obs7d
			}
			return "", time.Time{}
		}
	}
	if kind == "agy" {
		if m := reResetsIn.FindStringSubmatch(content); len(m) == 4 && (m[1] != "" || m[2] != "" || m[3] != "") {
			h, _ := strconv.Atoi(m[1])
			mn, _ := strconv.Atoi(m[2])
			sec, _ := strconv.Atoi(m[3])
			dur := time.Duration(h)*time.Hour + time.Duration(mn)*time.Minute + time.Duration(sec)*time.Second
			until := at.Add(dur)
			pool5h, pool7d := forecast.LogicalFiveHour, forecast.LogicalSevenDay
			bkt5h, bkt7d := quota.AgyGeminiBucket, quota.AgyGeminiWeeklyBucket
			if strings.Contains(content, "Third-party quota") {
				pool5h, pool7d = forecast.LogicalClaudeGPTFiveHour, forecast.LogicalClaudeGPTSevenDay
				bkt5h, bkt7d = quota.AgyClaudeGPTBucket, quota.AgyClaudeGPTWeeklyBucket
			}
			obs5h, ok5h := obsFor(pool5h)
			obs7d, ok7d := obsFor(pool7d)
			fits5h := ok5h && resetMatchesUntil(obs5h, until)
			fits7d := ok7d && resetMatchesUntil(obs7d, until)
			if fits5h && !fits7d {
				return bkt5h, until
			}
			if fits7d && !fits5h {
				return bkt7d, until
			}
			return "", time.Time{}
		}
	}
	for _, ch := range cacheHits {
		if ch.Base == base && ch.Bucket != "" && !ch.Until.IsZero() && !ch.At.After(at) && at.Sub(ch.At) <= 30*time.Minute {
			pool := poolForBucket(ch.Bucket)
			if pool == "" {
				continue
			}
			if obs, ok := obsFor(pool); ok && resetMatchesUntil(obs, ch.Until) {
				return ch.Bucket, ch.Until
			}
		}
	}
	return "", time.Time{}
}

func loadLimitHitMessages(ctx context.Context, conn *sql.DB, since time.Time) ([]limitHitEvent, error) {
	sinceStr := ""
	if !since.IsZero() {
		sinceStr = since.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	rows, err := conn.QueryContext(ctx, `
		SELECT m.created_at, b.kind,
			COALESCE(
				r.runtime_identity,
				(SELECT r2.runtime_identity FROM runs r2
				 WHERE r2.bot_id = b.id AND r2.started_at <= m.created_at
				   AND (r2.ended_at IS NULL OR r2.ended_at >= m.created_at)
				 ORDER BY r2.started_at DESC LIMIT 1)
			) AS eff_identity,
			m.content
		FROM messages m
		JOIN conversations c ON m.conversation_id = c.id
		JOIN bots b ON c.bot_id = b.id
		LEFT JOIN turns t ON m.turn_id = t.id
		LEFT JOIN runs r ON t.run_id = r.id
		WHERE m.source IN ('hook', 'system')
		  AND m.created_at >= ?
		  AND (m.content LIKE '%You''ve hit your limit%'
		    OR m.content LIKE '%You’ve hit your limit%'
		    OR m.content LIKE '%You''ve hit your usage limit%'
		    OR m.content LIKE '%You’ve hit your usage limit%'
		    OR m.content LIKE '%ResourceExhausted%'
		    OR m.content LIKE '%quota exceeded%')
		ORDER BY m.created_at ASC`, sinceStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []limitHitEvent
	for rows.Next() {
		var ts, kind, content string
		var ident sql.NullString
		if err := rows.Scan(&ts, &kind, &ident, &content); err != nil {
			return nil, err
		}
		at, ok := quota.ParseUTC(ts)
		if !ok {
			continue
		}
		if !ident.Valid {
			hits = append(hits, limitHitEvent{Kind: kind, At: at, Content: content, Source: "messages", AccountUncertain: true})
			continue
		}
		var idPtr *string
		if v := strings.TrimSpace(ident.String); v != "" && v != "cc0" && v != "co0" && v != "ag0" && v != "gk0" {
			idPtr = &v
		}
		base := quota.QuotaBase(kind, idPtr)
		hits = append(hits, limitHitEvent{Base: base, Kind: kind, At: at, Content: content, Source: "messages"})
	}
	return hits, rows.Err()
}

func poolForBucket(bucket string) string {
	switch bucket {
	case "five_hour", quota.AgyGeminiBucket:
		return forecast.LogicalFiveHour
	case "seven_day", quota.AgyGeminiWeeklyBucket:
		return forecast.LogicalSevenDay
	case quota.AgyClaudeGPTBucket:
		return forecast.LogicalClaudeGPTFiveHour
	case quota.AgyClaudeGPTWeeklyBucket:
		return forecast.LogicalClaudeGPTSevenDay
	case "fable":
		return forecast.LogicalFable
	default:
		return ""
	}
}

func bucketMatchesPool(bucket, pool string) bool {
	return pool != "" && poolForBucket(bucket) == pool
}

func matchWindowHitOnce(hits []limitHitEvent, used map[int]bool, w forecast.Window, pool string, winLen time.Duration) (confirmed bool, hitUncertain bool, outcomeUncertain bool) {
	winStart := w.ResetsAt.Add(-winLen)
	sawUncertain := false
	for _, h := range hits {
		if used[h.ID] {
			continue
		}
		if h.At.Before(winStart) || !h.At.Before(w.ResetsAt) {
			continue
		}
		if h.AccountUncertain || h.Bucket == "" {
			sawUncertain = true
			continue
		}
		if bucketMatchesPool(h.Bucket, pool) {
			used[h.ID] = true
			confirmed = true
		}
	}
	if !confirmed && sawUncertain {
		hitUncertain = true
		if w.MaxUsed < 99.0 {
			outcomeUncertain = true
		}
	}
	return confirmed, hitUncertain, outcomeUncertain
}

func limitHitActiveAt(hits []limitHitEvent, t time.Time, pool string) bool {
	for _, h := range hits {
		if h.AccountUncertain || !bucketMatchesPool(h.Bucket, pool) {
			continue
		}
		if h.At.After(t) {
			continue
		}
		if !h.Until.IsZero() {
			if t.Before(h.Until) {
				return true
			}
		} else if t.Sub(h.At) <= 30*time.Minute {
			return true
		}
	}
	return false
}

func isZeroUnstartedSample(s forecast.Sample, defaultLen time.Duration) bool {
	if s.Used > 0 {
		return false
	}
	return s.ResetsAt.IsZero() || s.ResetsAt.Sub(s.At) >= defaultLen-quotaratio.Slack
}

func latestSampleForTarget(prefix []forecast.Sample, tScore, targetReset time.Time, defaultLen time.Duration) (forecast.Sample, bool) {
	if len(prefix) == 0 {
		return forecast.Sample{}, false
	}
	latest := prefix[len(prefix)-1]
	if latest.Source != "" && isZeroUnstartedSample(latest, defaultLen) {
		agreed := map[string]bool{latest.Source: true}
		for i := len(prefix) - 2; i >= 0; i-- {
			s := prefix[i]
			if s.Source == "" {
				continue
			}
			if isZeroUnstartedSample(s, defaultLen) {
				agreed[s.Source] = true
				continue
			}
			if agreed[s.Source] {
				continue
			}
			if !s.ResetsAt.IsZero() && s.ResetsAt.After(tScore) {
				latest = s
				break
			}
		}
	}
	if latest.ResetsAt.IsZero() {
		return forecast.Sample{}, false
	}
	if !quotaratio.SameWindow(latest.ResetsAt, targetReset) && latest.ResetsAt.Sub(targetReset).Abs() > forecast.ResetStepJitter {
		return forecast.Sample{}, false
	}
	return latest, true
}

func samplesUpTo(all []forecast.Sample, t time.Time) []forecast.Sample {
	idx, _ := slices.BinarySearchFunc(all, t.Add(time.Nanosecond), func(s forecast.Sample, target time.Time) int {
		return s.At.Compare(target)
	})
	return all[:idx]
}

func addStats(dst *evalStats, src evalStats) {
	dst.ClosedWindows += src.ClosedWindows
	dst.EmptyWindows += src.EmptyWindows
	dst.CutShort += src.CutShort
	dst.CutShortZero += src.CutShortZero
	dst.StartExhausted += src.StartExhausted
	dst.Unfinished += src.Unfinished
	dst.Scored += src.Scored
	dst.OutcomeUncertain += src.OutcomeUncertain
	dst.FirstAfterPoint += src.FirstAfterPoint
	dst.WrongWindow += src.WrongWindow
	dst.AlreadyExhausted += src.AlreadyExhausted
	dst.RanOut99 += src.RanOut99
	dst.RealLimitHits += src.RealLimitHits
	dst.UncertainHits += src.UncertainHits
	dst.RanOutAny += src.RanOutAny
	dst.RanOutAmpleAny += src.RanOutAmpleAny
	dst.Ample += src.Ample
	dst.Watch += src.Watch
	dst.Short += src.Short
	dst.Unknown += src.Unknown
	dst.AmpleRanOut += src.AmpleRanOut
	dst.ShortDidNot += src.ShortDidNot
}

func finalizeTotal(t *evalStats) {
	t.Series = "TOTAL"
	t.AmpleFailLo, t.AmpleFailHi = wilson95(t.AmpleRanOut, t.Ample)
	t.ShortFalseLo, t.ShortFalseHi = wilson95(t.ShortDidNot, t.Short)
}

func wilson95(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 0
	}
	const z = 1.959963984540054
	nf := float64(n)
	p := float64(k) / nf
	z2 := z * z
	denom := 1.0 + z2/nf
	center := (p + z2/(2*nf)) / denom
	half := (z * math.Sqrt((p*(1-p)+z2/(4*nf))/nf)) / denom
	return max(0.0, center-half), min(1.0, center+half)
}

func formatReport(rep *backtestReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Span: %.2f days | Raw keys: %d -> Merged accounts: %d | No-5h accounts: %v | Limit hits: cache=%d msg=%d\n\n",
		rep.SpanDays, rep.RawKeys, rep.MergedAccounts, rep.NoFiveHourAccts, rep.LimitHitCacheCnt, rep.LimitHitMsgCnt)
	for _, s := range rep.Summaries {
		fmt.Fprintf(&b, "=== %s | %s | %s ===\n", s.Class, s.Method, s.Point)
		fmt.Fprintf(&b, "%-10s %-18s %4s %3s %3s %3s | %4s %3s %3s %3s %3s | %3s %3s %3s %3s | %4s %4s %4s %4s | %7s %15s | %7s %15s\n",
			"Series", "Pool", "Clsd", "Cut", "Ex0", "Unf", "Scrd", "Unc", "Aft", "Wrg", "A98", "R99", "Hit", "HUn", "Any",
			"Ampl", "Wtch", "Shrt", "Unkn", "AmpFail", "AmpFail95%CI", "ShtFals", "ShtFals95%CI")
		for _, r := range s.Rows {
			writeRow(&b, r)
		}
		writeRow(&b, s.Total)
		if s.Class == "5h" && s.DaysTo100 > 0 {
			fmt.Fprintf(&b, "Pace: %.1f ample 5h/day -> ~%.1f days for 100 closed ample 5h windows | Empty=0%% left out: %d | CutShort(zero=%d, active=%d)",
				float64(s.Total.Ample)/rep.SpanDays, s.DaysTo100, s.Total.EmptyWindows, s.Total.CutShortZero, s.Total.CutShort-s.Total.CutShortZero)
			if s.Method == "hand" && s.Point == "50%" {
				fmt.Fprintf(&b, " | RunOut ample at any reading: %d/%d", s.Total.RanOutAmpleAny, s.Total.RanOutAny)
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "=== Hold-out (5h) ===\n")
	for _, h := range rep.Holdout {
		note := ""
		if h.TooSmallToChoose {
			note = " (too small to choose)"
		}
		fmt.Fprintf(&b, "Point=%s Train=%v -> Chosen=%s%s | Test=%v: clsd=%d scrd=%d ranOut=%d ampl=%d (fail=%d [%.1f%%-%.1f%%]) wtch=%d shrt=%d (false=%d [%.1f%%-%.1f%%]) unkn=%d\n",
			h.Point, h.TrainAccounts, h.ChosenMethod, note, h.TestAccounts,
			h.TestTotal.ClosedWindows, h.TestTotal.Scored, h.TestTotal.RanOutAny,
			h.TestTotal.Ample, h.TestTotal.AmpleRanOut, h.TestTotal.AmpleFailLo*100, h.TestTotal.AmpleFailHi*100,
			h.TestTotal.Watch,
			h.TestTotal.Short, h.TestTotal.ShortDidNot, h.TestTotal.ShortFalseLo*100, h.TestTotal.ShortFalseHi*100,
			h.TestTotal.Unknown)
	}
	return b.String()
}

func writeRow(b *strings.Builder, r evalStats) {
	fmt.Fprintf(b, "%-10s %-18s %4d %3d %3d %3d | %4d %3d %3d %3d %3d | %3d %3d %3d %3d | %4d %4d %4d %4d | %3d/%-3d [%5.1f%%,%5.1f%%] | %3d/%-3d [%5.1f%%,%5.1f%%]\n",
		r.Series, r.Pool, r.ClosedWindows, r.CutShort, r.StartExhausted, r.Unfinished,
		r.Scored, r.OutcomeUncertain, r.FirstAfterPoint, r.WrongWindow, r.AlreadyExhausted,
		r.RanOut99, r.RealLimitHits, r.UncertainHits, r.RanOutAny,
		r.Ample, r.Watch, r.Short, r.Unknown,
		r.AmpleRanOut, r.Ample, r.AmpleFailLo*100, r.AmpleFailHi*100,
		r.ShortDidNot, r.Short, r.ShortFalseLo*100, r.ShortFalseHi*100)
}
