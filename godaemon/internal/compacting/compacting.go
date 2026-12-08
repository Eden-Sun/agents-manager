package compacting

import (
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	StaleSecs     int64 = 10 * 60
	HookGraceSecs int64 = 3
)

type mark struct {
	since      time.Time
	fromScreen bool
}

type Tracker struct {
	mu    sync.Mutex
	marks map[ports.RunID]mark
}

func New() *Tracker { return &Tracker{marks: make(map[ports.RunID]mark)} }

func age(now, since time.Time) int64 { return int64(now.Sub(since) / time.Second) }

func (t *Tracker) Begin(run ports.RunID, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.marks[run]
	if !ok || age(now, m.since) > StaleSecs {
		t.marks[run] = mark{since: now}
		return true
	}
	m.fromScreen = false
	t.marks[run] = m
	return false
}

func (t *Tracker) End(run ports.RunID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.marks[run]
	delete(t.marks, run)
	return ok
}

func (t *Tracker) MainActivity(run ports.RunID, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.marks[run]
	if !ok || m.fromScreen || age(now, m.since) <= HookGraceSecs {
		return false
	}
	delete(t.marks, run)
	return true
}

func (t *Tracker) ObserveScreen(run ports.RunID, shown bool, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.marks[run]
	if shown {
		if ok && age(now, m.since) <= StaleSecs {
			return false
		}
		t.marks[run] = mark{since: now, fromScreen: true}
		return true
	}
	if !ok || !m.fromScreen {
		return false
	}
	delete(t.marks, run)
	return true
}

func alphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r)
}

func ScreenShows(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		s := strings.TrimLeftFunc(strings.TrimSpace(line), func(r rune) bool { return !alphanumeric(r) })
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		if strings.HasPrefix(s, "Compacting conversation") && (strings.Contains(s, "…") || strings.Contains(s, "...")) {
			return true
		}
	}
	return false
}

func (t *Tracker) SinceAt(run ports.RunID, now time.Time) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.marks[run]
	if !ok || age(now, m.since) > StaleSecs {
		return time.Time{}, false
	}
	return m.since, true
}

func (t *Tracker) HookIsActive(run ports.RunID, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.marks[run]
	return ok && !m.fromScreen && age(now, m.since) <= StaleSecs
}

func (t *Tracker) JSONAt(run ports.RunID, now time.Time) *string {
	since, ok := t.SinceAt(run, now)
	if !ok {
		return nil
	}
	s := rstime.Time{Instant: since}.ISOMillis()
	return &s
}

func (t *Tracker) RetainRuns(active []ports.RunID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.marks {
		if !slices.Contains(active, id) {
			delete(t.marks, id)
		}
	}
}
