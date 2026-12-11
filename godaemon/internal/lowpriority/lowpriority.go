package lowpriority

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

const Command = "/low-priority"

const isoLayout = "2006-01-02T15:04:05.000Z"

const window = 5 * time.Hour

func CommandFor(kind string) (string, bool) {
	if kind == "claude" {
		return Command, true
	}
	return "", false
}

func DefaultAuto(role *string) bool { return role != nil && *role == "executor" }

func AutoEnabled(configured *bool, role *string) bool {
	if configured != nil {
		return *configured
	}
	return DefaultAuto(role)
}

type ReadingKind int

const (
	Active ReadingKind = iota
	Waiting
	Exhausted
)

type Reading struct {
	Kind      ReadingKind
	UntilText *string
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func ParseScreen(screen string) (Reading, bool) {
	var last Reading
	found := false
	if screen == "" {
		return last, false
	}
	for _, line := range strings.Split(strings.TrimSuffix(screen, "\n"), "\n") {
		if r, ok := parseLine(strings.TrimSpace(strings.TrimSuffix(line, "\r"))); ok {
			last, found = r, true
		}
	}
	return last, found
}

const untilPrefix = "lower priority until"

func parseLine(line string) (Reading, bool) {
	lower := asciiLower(line)
	if strings.Contains(lower, "used this week's lower-priority allowance") || strings.Contains(lower, "used this week’s lower-priority allowance") {
		return Reading{Kind: Exhausted}, true
	}
	if strings.Contains(lower, "waiting for capacity") && strings.Contains(lower, "lower priority") {
		return Reading{Kind: Waiting}, true
	}
	if strings.HasPrefix(lower, untilPrefix) {
		rest := strings.TrimSpace(line[len(untilPrefix):])
		if rest == "" {
			return Reading{Kind: Active}, true
		}
		return Reading{Kind: Active, UntilText: &rest}, true
	}
	if strings.Contains(lower, "continuing now at lower priority") || strings.Contains(lower, "lower-priority mode is back on") {
		return Reading{Kind: Active}, true
	}
	return Reading{}, false
}

type State struct {
	Active    bool
	Until     *string
	Waiting   bool
	Exhausted bool
}

func (s State) ActiveAt(now string) bool {
	return s.Active && (s.Until == nil || *s.Until > now)
}

type Action int

const (
	Start Action = iota
	Stop
)

func ActionFor(s State, now string) Action {
	if s.ActiveAt(now) {
		return Stop
	}
	return Start
}

var (
	mu     sync.Mutex
	states = map[string]State{}
)

func StateOf(bot string) State {
	mu.Lock()
	defer mu.Unlock()
	return states[bot]
}

func update(bot string, f func(*State)) {
	mu.Lock()
	defer mu.Unlock()
	s := states[bot]
	f(&s)
	states[bot] = s
}

func isoAt(t time.Time) *string {
	s := t.UTC().Format(isoLayout)
	return &s
}

func MarkStarted(bot string, until *string, now time.Time) {
	update(bot, func(s *State) {
		s.Active = true
		s.Until = until
		if s.Until == nil {
			s.Until = isoAt(now.Add(window))
		}
		s.Waiting = false
	})
}

func MarkStopped(bot string) {
	update(bot, func(s *State) {
		s.Active, s.Until, s.Waiting = false, nil, false
	})
}

func Observe(bot string, r Reading, until *string, now time.Time) {
	update(bot, func(s *State) {
		switch r.Kind {
		case Active:
			s.Active = true
			if until != nil {
				s.Until = until
			} else if s.Until == nil {
				s.Until = isoAt(now.Add(window))
			}
			s.Waiting, s.Exhausted = false, false
		case Waiting:
			s.Active = true
			if s.Until == nil {
				s.Until = isoAt(now.Add(window))
			}
			s.Waiting, s.Exhausted = true, false
		case Exhausted:
			s.Active, s.Waiting, s.Exhausted = false, false, true
		}
	})
}

func ShouldAutoSend(enabled bool, s State, now string, bucket *string) bool {
	return enabled && bucket != nil && *bucket == "five_hour" && !s.ActiveAt(now) && !s.Exhausted
}

func ObserveScreen(bot, screen string, now time.Time) (Reading, bool) {
	r, ok := ParseScreen(screen)
	if !ok {
		return r, false
	}
	var until *string
	if r.Kind == Active && r.UntilText != nil {
		until, _ = ParseUntil(*r.UntilText, now)
	}
	Observe(bot, r, until, now)
	return r, true
}

func ParseUntil(text string, now time.Time) (*string, bool) {
	return parseUntilIn(text, now, time.Local)
}

func parseUntilIn(text string, now time.Time, loc *time.Location) (*string, bool) {
	t := asciiLower(strings.TrimSpace(text))
	clock, meridiem, pm := t, false, false
	if rest, ok := strings.CutSuffix(t, "pm"); ok {
		clock, meridiem, pm = strings.TrimRight(rest, " \t\r\n"), true, true
	} else if rest, ok := strings.CutSuffix(t, "am"); ok {
		clock, meridiem = strings.TrimRight(rest, " \t\r\n"), true
	}
	hs, ms, ok := strings.Cut(clock, ":")
	if !ok {
		return nil, false
	}
	h, err1 := parseU32(hs)
	m, err2 := parseU32(ms)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	if meridiem {
		if h < 1 || h > 12 {
			return nil, false
		}
		h = h % 12
		if pm {
			h += 12
		}
	} else if h > 23 {
		return nil, false
	}
	if m > 59 {
		return nil, false
	}
	local := now.In(loc)
	at, ok := earliestLocal(local.Year(), local.Month(), local.Day(), int(h), int(m), loc)
	if !ok {
		return nil, false
	}
	if !at.After(now) {
		at = at.Add(24 * time.Hour)
	}
	return isoAt(at), true
}

func earliestLocal(y int, mo time.Month, d, h, m int, loc *time.Location) (time.Time, bool) {
	wall := time.Date(y, mo, d, h, m, 0, 0, time.UTC)
	var best time.Time
	found := false
	for _, probe := range []time.Duration{-24 * time.Hour, 24 * time.Hour} {
		_, off := wall.Add(probe).In(loc).Zone()
		c := wall.Add(-time.Duration(off) * time.Second)
		cy, cmo, cd := c.In(loc).Date()
		ch, cm, _ := c.In(loc).Clock()
		if cy == y && cmo == mo && cd == d && ch == h && cm == m && (!found || c.Before(best)) {
			best, found = c, true
		}
	}
	return best, found
}

func LetsThrough(bot string, bucket *string, now string) bool {
	return bucket != nil && *bucket == "five_hour" && StateOf(bot).ActiveAt(now)
}

func parseU32(s string) (uint64, error) {
	return strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(s), "+"), 10, 32)
}
