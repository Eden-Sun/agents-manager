package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
)

type limitHitEvent struct {
	Base   string
	At     time.Time
	Until  time.Time
	Bucket string
	Source string
}

type seriesKey struct {
	Account string
	Pool    string
}

type evalStats struct {
	Series         string  `json:"series"`
	Pool           string  `json:"pool"`
	ClosedWindows  int     `json:"closed_windows"`
	StartExhausted int     `json:"start_exhausted"`
	Unfinished     int     `json:"unfinished"`
	RanOut99       int     `json:"ran_out_99"`
	RealLimitHits  int     `json:"real_limit_hits"`
	RanOutAny      int     `json:"ran_out_any"`
	Evals          int     `json:"evals"`
	Ample          int     `json:"ample"`
	Watch          int     `json:"watch"`
	Short          int     `json:"short"`
	Unknown        int     `json:"unknown"`
	AmpleRanOut    int     `json:"ample_ran_out"`
	ShortDidNot    int     `json:"short_did_not"`
	AmpleFailLo    float64 `json:"ample_fail_ci95_lo"`
	AmpleFailHi    float64 `json:"ample_fail_ci95_hi"`
	ShortFalseLo   float64 `json:"short_false_ci95_lo"`
	ShortFalseHi   float64 `json:"short_false_ci95_hi"`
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
	TrainAccounts []string  `json:"train_accounts"`
	TestAccounts  []string  `json:"test_accounts"`
	ChosenMethod  string    `json:"chosen_method"`
	Point         string    `json:"point"`
	TestTotal     evalStats `json:"test_total"`
}

type backtestReport struct {
	SpanDays         float64         `json:"span_days"`
	MergedAccounts   int             `json:"merged_accounts"`
	RawKeys          int             `json:"raw_keys"`
	LimitHitCacheCnt int             `json:"limit_hit_cache_count"`
	LimitHitMsgCnt   int             `json:"limit_hit_msg_count"`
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

	allHits := append(cacheHits, msgHits...)
	canonicalBase := func(key string) string {
		_, base := forecast.AccountBase(key)
		if mapped, ok := accAlias[base]; ok && mapped != "" {
			return mapped
		}
		return base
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

	hitsByBase := map[string][]limitHitEvent{}
	for _, h := range allHits {
		b := canonicalBase(h.Base)
		hitsByBase[b] = append(hitsByBase[b], h)
	}

	type seriesData struct {
		masked string
		base   string
		pool   string
		class  forecast.PoolClass
		stream []forecast.Sample
	}
	var allSeries []seriesData
	for _, b := range bases {
		streams := forecast.ExtractHistorySamples(byAccount[b])
		pools := make([]string, 0, len(streams))
		for p := range streams {
			pools = append(pools, p)
		}
		sort.Strings(pools)
		for _, p := range pools {
			st := streams[p]
			slices.SortStableFunc(st.Samples, func(x, y forecast.Sample) int { return x.At.Compare(y.At) })
			allSeries = append(allSeries, seriesData{
				masked: maskByBase[b],
				base:   b,
				pool:   p,
				class:  st.Class,
				stream: st.Samples,
			})
		}
	}

	spanDays := maxAt.Sub(minAt).Hours() / 24.0
	if spanDays <= 0 {
		spanDays = 1
	}

	evalSeries := func(sd seriesData, method forecast.Method, frac float64) evalStats {
		cfg := forecast.DefaultConfig(sd.class)
		cfg.Method = method
		wins := forecast.CleanWindows(sd.stream, cfg, maxAt)
		st := evalStats{Series: sd.masked, Pool: sd.pool}
		hits := hitsByBase[sd.base]

		for _, w := range wins {
			if !w.Closed {
				st.Unfinished++
				continue
			}
			if w.StartUsed >= 99.0 {
				st.StartExhausted++
				continue
			}
			if w.MaxUsed == 0 {
				continue
			}
			st.ClosedWindows++
			ranOut99 := w.MaxUsed >= 99.0
			realHit := windowHasLimitHit(hits, w, sd.pool)
			ranOut := ranOut99 || realHit
			if ranOut99 {
				st.RanOut99++
			}
			if realHit {
				st.RealLimitHits++
			}
			if ranOut {
				st.RanOutAny++
			}

			winLen := w.ObservedLen
			if winLen <= 0 {
				winLen = sd.class.DefaultLen()
			}
			tScore := w.ResetsAt.Add(-time.Duration(float64(winLen) * (1.0 - frac)))
			if tScore.Before(sd.stream[0].At) || tScore.After(maxAt) {
				continue
			}
			prefix := samplesUpTo(sd.stream, tScore)
			hitActive := limitHitActiveAt(hits, tScore, sd.pool)
			r := forecast.Evaluate(prefix, tScore, cfg, hitActive)
			st.Evals++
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
	}

	points := []struct {
		label string
		frac  float64
	}{{"50%", 0.50}, {"80%", 0.80}}

	methods5h := []forecast.Method{forecast.MethodHand, forecast.MethodBurstP90, forecast.MethodBurstP75}
	for _, pt := range points {
		for _, m := range methods5h {
			sum := methodSummary{Method: string(m), Point: pt.label, Class: "5h"}
			for _, sd := range allSeries {
				if sd.class != forecast.Pool5h {
					continue
				}
				st := evalSeries(sd, m, pt.frac)
				if st.ClosedWindows > 0 || st.Unfinished > 0 || st.StartExhausted > 0 {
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
			st := evalSeries(sd, forecast.MethodHand, pt.frac)
			if st.ClosedWindows > 0 || st.Unfinished > 0 || st.StartExhausted > 0 {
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
		bestMethod := forecast.MethodHand
		bestScore := math.Inf(1)
		for _, m := range methods5h {
			var tot evalStats
			for _, sd := range allSeries {
				if sd.class == forecast.Pool5h && trainSet[sd.masked] {
					addStats(&tot, evalSeries(sd, m, frac))
				}
			}
			ampleFailRate := 0.0
			if tot.Ample > 0 {
				ampleFailRate = float64(tot.AmpleRanOut) / float64(tot.Ample)
			}
			shortFalseRate := 0.0
			if tot.Short > 0 {
				shortFalseRate = float64(tot.ShortDidNot) / float64(tot.Short)
			}
			score := ampleFailRate*10.0 + shortFalseRate
			if score < bestScore {
				bestScore = score
				bestMethod = m
			}
		}
		var testTot evalStats
		for _, sd := range allSeries {
			if sd.class == forecast.Pool5h && testSet[sd.masked] {
				addStats(&testTot, evalSeries(sd, bestMethod, frac))
			}
		}
		finalizeTotal(&testTot)
		return holdoutFold{
			TrainAccounts: train,
			TestAccounts:  test,
			ChosenMethod:  string(bestMethod),
			Point:         ptLabel,
			TestTotal:     testTot,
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

func loadQuotaCache(ctx context.Context, conn *sql.DB) (map[string]string, []limitHitEvent, error) {
	rows, err := conn.QueryContext(ctx, `SELECT key, quota_json FROM quota_cache`)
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
		if q.Account != nil && strings.TrimSpace(*q.Account) != "" {
			acc := strings.TrimSpace(*q.Account)
			if prev, ok := accToBase[acc]; ok {
				alias[base] = prev
			} else {
				accToBase[acc] = base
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
			hits = append(hits, limitHitEvent{Base: base, At: at, Until: until, Bucket: bkt, Source: "quota_cache"})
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

func loadLimitHitMessages(ctx context.Context, conn *sql.DB, since time.Time) ([]limitHitEvent, error) {
	sinceStr := ""
	if !since.IsZero() {
		sinceStr = since.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	rows, err := conn.QueryContext(ctx, `
		SELECT m.created_at, b.kind, b.identity, m.content
		FROM messages m
		JOIN conversations c ON m.conversation_id = c.id
		JOIN bots b ON c.bot_id = b.id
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
		var idPtr *string
		if ident.Valid && strings.TrimSpace(ident.String) != "" {
			v := strings.TrimSpace(ident.String)
			if v != "cc0" && v != "co0" && v != "ag0" && v != "gk0" {
				idPtr = &v
			}
		}
		base := quota.QuotaBase(kind, idPtr)
		hits = append(hits, limitHitEvent{Base: base, At: at, Source: "messages"})
	}
	return hits, rows.Err()
}

func bucketMatchesPool(bucket, pool string) bool {
	if bucket == "" {
		return true
	}
	switch bucket {
	case "five_hour", quota.AgyGeminiBucket:
		return pool == forecast.LogicalFiveHour
	case "seven_day", quota.AgyGeminiWeeklyBucket:
		return pool == forecast.LogicalSevenDay
	case quota.AgyClaudeGPTBucket:
		return pool == forecast.LogicalClaudeGPTFiveHour
	case quota.AgyClaudeGPTWeeklyBucket:
		return pool == forecast.LogicalClaudeGPTSevenDay
	case "fable":
		return pool == forecast.LogicalFable
	default:
		return true
	}
}

func windowHasLimitHit(hits []limitHitEvent, w forecast.Window, pool string) bool {
	start := w.FirstAt.Add(-5 * time.Minute)
	end := w.ResetsAt.Add(5 * time.Minute)
	for _, h := range hits {
		if !bucketMatchesPool(h.Bucket, pool) {
			continue
		}
		if !h.At.Before(start) && !h.At.After(end) {
			return true
		}
	}
	return false
}

func limitHitActiveAt(hits []limitHitEvent, t time.Time, pool string) bool {
	for _, h := range hits {
		if !bucketMatchesPool(h.Bucket, pool) {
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

func samplesUpTo(all []forecast.Sample, t time.Time) []forecast.Sample {
	idx, _ := slices.BinarySearchFunc(all, t.Add(time.Nanosecond), func(s forecast.Sample, target time.Time) int {
		return s.At.Compare(target)
	})
	return all[:idx]
}

func addStats(dst *evalStats, src evalStats) {
	dst.ClosedWindows += src.ClosedWindows
	dst.StartExhausted += src.StartExhausted
	dst.Unfinished += src.Unfinished
	dst.RanOut99 += src.RanOut99
	dst.RealLimitHits += src.RealLimitHits
	dst.RanOutAny += src.RanOutAny
	dst.Evals += src.Evals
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
	fmt.Fprintf(&b, "Span: %.2f days | Raw keys: %d -> Merged accounts: %d | Limit hits: cache=%d msg=%d\n\n",
		rep.SpanDays, rep.RawKeys, rep.MergedAccounts, rep.LimitHitCacheCnt, rep.LimitHitMsgCnt)
	for _, s := range rep.Summaries {
		fmt.Fprintf(&b, "=== %s | %s | %s ===\n", s.Class, s.Method, s.Point)
		fmt.Fprintf(&b, "%-10s %-18s %4s %4s %4s %4s %4s | %4s %4s %4s %4s | %7s %15s | %7s %15s\n",
			"Series", "Pool", "Clsd", "Exh0", "Unfn", "R99", "Hit", "Ampl", "Wtch", "Shrt", "Unkn",
			"AmpFail", "AmpFail95%CI", "ShtFals", "ShtFals95%CI")
		for _, r := range s.Rows {
			writeRow(&b, r)
		}
		writeRow(&b, s.Total)
		if s.Class == "5h" && s.DaysTo100 > 0 {
			fmt.Fprintf(&b, "Pace: %.1f ample 5h/day -> ~%.1f days for 100 closed ample 5h windows\n",
				float64(s.Total.Ample)/rep.SpanDays, s.DaysTo100)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "=== Hold-out (5h) ===\n")
	for _, h := range rep.Holdout {
		fmt.Fprintf(&b, "Point=%s Train=%v -> Chosen=%s | Test=%v: clsd=%d ranOut=%d ampl=%d (fail=%d [%.1f%%-%.1f%%]) wtch=%d shrt=%d (false=%d [%.1f%%-%.1f%%]) unkn=%d\n",
			h.Point, h.TrainAccounts, h.ChosenMethod, h.TestAccounts,
			h.TestTotal.ClosedWindows, h.TestTotal.RanOutAny,
			h.TestTotal.Ample, h.TestTotal.AmpleRanOut, h.TestTotal.AmpleFailLo*100, h.TestTotal.AmpleFailHi*100,
			h.TestTotal.Watch,
			h.TestTotal.Short, h.TestTotal.ShortDidNot, h.TestTotal.ShortFalseLo*100, h.TestTotal.ShortFalseHi*100,
			h.TestTotal.Unknown)
	}
	return b.String()
}

func writeRow(b *strings.Builder, r evalStats) {
	fmt.Fprintf(b, "%-10s %-18s %4d %4d %4d %4d %4d | %4d %4d %4d %4d | %3d/%-3d [%5.1f%%,%5.1f%%] | %3d/%-3d [%5.1f%%,%5.1f%%]\n",
		r.Series, r.Pool, r.ClosedWindows, r.StartExhausted, r.Unfinished, r.RanOut99, r.RealLimitHits,
		r.Ample, r.Watch, r.Short, r.Unknown,
		r.AmpleRanOut, r.Ample, r.AmpleFailLo*100, r.AmpleFailHi*100,
		r.ShortDidNot, r.Short, r.ShortFalseLo*100, r.ShortFalseHi*100)
}
