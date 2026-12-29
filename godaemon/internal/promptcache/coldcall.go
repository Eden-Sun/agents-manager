package promptcache

import (
	"math"
	"strings"
	"time"
)

const (
	coldMinUncached  = 50_000
	coldNextWithin   = 5 * time.Minute
	coldResetSkew    = 2 * time.Minute
	fiveHourMinutes  = 300
	fullWindowPct    = 100
	turnContextMark  = `"turn_context"`
	coldPctPrecision = 10
	SevenDayWindow   = "7d"
)

type ColdCall struct {
	At       time.Time
	Model    string
	Plan     string
	Uncached int64
	Cached   int64
	Pct      float64
	ResetsAt time.Time
	Window   string
}

type ColdRate struct {
	PctPerToken float64
	Cached      int64
	Window      string
}

type codexCall struct {
	at       time.Time
	model    string
	plan     string
	total    int64
	uncached int64
	cached   int64
	usedPct  float64
	resetsAt time.Time
}

type callTracker struct {
	model string
	prev  *codexCall
}

func (t *callTracker) feed(text string) []ColdCall {
	var out []ColdCall
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.Contains(line, turnContextMark) {
			if v, ok := decodeObject(line); ok {
				if typ, _ := strOf(v, "type"); typ == "turn_context" {
					t.model, _ = strOf(v, "payload", "model")
				}
			}
			continue
		}
		usage, total, ok := ParseTokenCountWithTotal(line)
		if !ok {
			continue
		}
		if total == nil || usage.Input <= 0 || usage.Compacted {
			t.prev = nil
			continue
		}
		if t.prev != nil && t.prev.total == total.Input {
			continue
		}
		limits, ok := parseRateLimits(line)
		window, hasWindow := fiveHourWindow(limits)
		if !ok || !hasWindow {
			t.prev = nil
			continue
		}
		next := &codexCall{
			at: limits.At, model: t.model, plan: limits.Plan, total: total.Input,
			uncached: usage.Input - usage.Cached, cached: usage.Cached,
			usedPct: window.UsedPct, resetsAt: time.Unix(window.ResetsAtUnix, 0).UTC(),
		}
		if t.prev != nil && t.prev.total+usage.Input == next.total {
			if c, ok := costOf(*t.prev, *next); ok {
				out = append(out, c)
			}
		}
		t.prev = next
	}
	return out
}

func fiveHourWindow(r RateLimits) (RateWindow, bool) {
	for _, w := range r.Windows {
		if w.Minutes == fiveHourMinutes && w.ResetsAtUnix > 0 {
			return w, true
		}
	}
	return RateWindow{}, false
}

func costOf(call, next codexCall) (ColdCall, bool) {
	c, ok := pairedCost(call, next, coldNextWithin)
	return c, ok && c.Pct > 0
}

func pairedCost(call, next codexCall, within time.Duration) (ColdCall, bool) {
	pct := next.usedPct - call.usedPct
	wait := next.at.Sub(call.at)
	if call.model == "" || call.plan != next.plan || call.uncached < coldMinUncached || pct < 0 || next.usedPct >= fullWindowPct ||
		wait < 0 || wait > within || next.resetsAt.Sub(call.resetsAt).Abs() > coldResetSkew {
		return ColdCall{}, false
	}
	return ColdCall{At: call.at, Model: call.model, Plan: call.plan, Uncached: call.uncached, Cached: call.cached, Pct: pct, ResetsAt: call.resetsAt}, true
}

func (s *Store) TakeColdCalls(runID string) []ColdCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil {
		return nil
	}
	calls := e.cold
	e.cold = nil
	return calls
}

func (s *Store) CodexModel(runID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[runID]; e != nil {
		return e.calls.model
	}
	return ""
}

func (s *Store) SetColdRate(runID string, rate *ColdRate) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil {
		return false
	}
	return e.setRate(rate, e.recache)
}

func (s *Store) ColdCost(runID string) (float64, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil {
		return 0, "", false
	}
	pct, ok := e.coldPct()
	if !ok {
		return 0, "", false
	}
	return pct, e.rate.Window, true
}

func (e *entry) coldPct() (float64, bool) {
	if e.rate == nil {
		return 0, false
	}
	tokens := e.recache
	if e.usage != nil {
		tokens = e.usage.Input
	}
	if tokens <= 0 {
		return 0, false
	}
	pct := float64(max(tokens-e.rate.Cached, 0)) * e.rate.PctPerToken
	return math.Round(pct*coldPctPrecision) / coldPctPrecision, true
}

func (e *entry) setRate(rate *ColdRate, recache int64) bool {
	before, had := e.coldPct()
	var window string
	if e.rate != nil {
		window = e.rate.Window
	}
	e.rate, e.recache = rate, recache
	after, has := e.coldPct()
	return had != has || before != after || has && window != rate.Window
}

func (s *Store) SetStatuslineColdRate(runID string, rate *ColdRate, recache int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entryLocked(runID).setRate(rate, recache)
}
