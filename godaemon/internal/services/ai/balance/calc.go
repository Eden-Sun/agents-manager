package balance

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type Attempt struct {
	At        string
	MicroUSD  int64
	Uncertain bool
	FromSpend bool
}

func (a Attempt) usd() float64 { return float64(a.MicroUSD) / 1_000_000 }

type Bucket struct {
	StartingAt string   `json:"starting_at"`
	EndingAt   string   `json:"ending_at"`
	Results    []Amount `json:"results"`
}

type Amount struct {
	Currency *string `json:"currency"`
	Amount   *string `json:"amount"`
}

type Calculation struct {
	AnchorUSD      float64
	AnchorAt       string
	SpentUSD       float64
	RemainingUSD   float64
	UncertainUSD   float64
	ReportThrough  *string
	LocalSince     string
	TDayLocalUSD   float64
	ReportUSD      float64
	RecentLocalUSD float64
}

func (c Calculation) body() map[string]any {
	return map[string]any{
		"configured":          true,
		"anchor":              map[string]any{"usd": c.AnchorUSD, "at": c.AnchorAt},
		"spent_usd":           c.SpentUSD,
		"remaining_usd":       c.RemainingUSD,
		"estimate":            true,
		"uncertain_usd":       c.UncertainUSD,
		"remaining_floor_usd": c.RemainingUSD - c.UncertainUSD,
		"report_through":      c.ReportThrough,
		"local_since":         c.LocalSince,
		"breakdown": map[string]any{
			"t_day_local_usd":  c.TDayLocalUSD,
			"report_usd":       c.ReportUSD,
			"recent_local_usd": c.RecentLocalUSD,
		},
	}
}

func iso(t time.Time) string { return rstime.Time{Instant: t}.ISOMillis() }

func startOfDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func startOfNextDay(t time.Time) time.Time { return startOfDay(t).AddDate(0, 0, 1) }

func floorToHour(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, time.UTC)
}

func ceilToHour(t time.Time) time.Time {
	floor := floorToHour(t)
	if floor.Equal(t) {
		return floor
	}
	return floor.Add(time.Hour)
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func parseStamp(s string) (time.Time, error) {
	t, ok := rstime.ParseRFC3339(s)
	if !ok {
		return time.Time{}, fmt.Errorf("invalid RFC3339 timestamp '%s'", s)
	}
	return t.Instant, nil
}

func centsToUSD(s string) (float64, error) {
	text := strings.TrimSpace(s)
	cents, err := strconv.ParseFloat(text, 64)
	if err != nil || strings.ContainsAny(text, "xX_") {
		return 0, fmt.Errorf("invalid cost_report amount '%s': invalid float literal", s)
	}
	return cents / 100, nil
}

func (b Bucket) window() (start, end time.Time, err error) {
	if start, err = parseStamp(b.StartingAt); err != nil {
		return start, end, err
	}
	end, err = parseStamp(b.EndingAt)
	return start, end, err
}

func (b Bucket) usd() (float64, error) {
	sum := 0.0
	for _, r := range b.Results {
		if r.Amount == nil {
			continue
		}
		v, err := centsToUSD(*r.Amount)
		if err != nil {
			return 0, err
		}
		sum += v
	}
	return sum, nil
}

func daily(anchorUSD float64, anchor time.Time, buckets []Bucket, attempts []Attempt, now time.Time) (Calculation, error) {
	nextDay := startOfNextDay(anchor)
	c := Calculation{AnchorUSD: anchorUSD, AnchorAt: iso(anchor)}
	add := func(a Attempt, sum *float64) {
		if a.Uncertain {
			sum = &c.UncertainUSD
		}
		*sum += a.usd()
	}
	for _, a := range attempts {
		if at, err := parseStamp(a.At); err == nil && !at.Before(anchor) && at.Before(nextDay) {
			add(a, &c.TDayLocalUSD)
		}
	}
	since := nextDay
	sorted := slices.Clone(buckets)
	slices.SortStableFunc(sorted, func(a, b Bucket) int { return strings.Compare(a.StartingAt, b.StartingAt) })
	for _, b := range sorted {
		start, end, err := b.window()
		if err != nil {
			return c, err
		}
		if start.Before(nextDay) || end.After(startOfDay(now)) {
			continue
		}
		usd, err := b.usd()
		if err != nil {
			return c, err
		}
		c.ReportUSD += usd
		if c.ReportThrough == nil {
			since = end
		}
		since = later(since, end)
		through := iso(since)
		c.ReportThrough = &through
	}
	for _, a := range attempts {
		if at, err := parseStamp(a.At); err == nil && !at.Before(since) {
			add(a, &c.RecentLocalUSD)
		}
	}
	return c.settle(since), nil
}

func hourly(anchorUSD float64, anchor time.Time, buckets []Bucket, refreshed *time.Time, attempts []Attempt, now time.Time) (Calculation, error) {
	firstHour := ceilToHour(anchor)
	through := firstHour
	if refreshed != nil {
		limit := *refreshed
		if now.Before(limit) {
			limit = now
		}
		through = later(floorToHour(limit), firstHour)
	}
	c := Calculation{AnchorUSD: anchorUSD, AnchorAt: iso(anchor)}
	for _, a := range attempts {
		at, err := parseStamp(a.At)
		if err != nil {
			continue
		}
		head := !at.Before(anchor) && at.Before(firstHour)
		switch {
		case !head && at.Before(through):
		case a.Uncertain:
			c.UncertainUSD += a.usd()
		case head:
			c.TDayLocalUSD += a.usd()
		default:
			c.RecentLocalUSD += a.usd()
		}
	}
	for _, b := range buckets {
		start, end, err := b.window()
		if err != nil {
			return c, err
		}
		if start.Before(firstHour) || end.After(through) {
			continue
		}
		for _, r := range b.Results {
			if r.Amount == nil {
				continue
			}
			v, err := centsToUSD(*r.Amount)
			if err != nil {
				return c, err
			}
			c.ReportUSD += v
		}
	}
	if through.After(firstHour) {
		s := iso(through)
		c.ReportThrough = &s
	}
	return c.settle(through), nil
}

func (c Calculation) settle(localSince time.Time) Calculation {
	c.LocalSince = iso(localSince)
	c.SpentUSD = c.TDayLocalUSD + c.ReportUSD + c.RecentLocalUSD
	c.RemainingUSD = c.AnchorUSD - c.SpentUSD
	return c
}
