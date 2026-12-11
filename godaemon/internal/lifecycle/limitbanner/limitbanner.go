package limitbanner

import (
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

type Sighting int

const (
	FirstRead Sighting = iota
	Old
	New
)

type Table struct {
	mu     sync.Mutex
	counts map[string]map[string]int
}

func NewTable() *Table { return &Table{counts: map[string]map[string]int{}} }

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func bannerKey(notice string) string {
	squashed := squash(notice)
	if i := strings.Index(squashed, "try again at"); i >= 0 {
		return strings.TrimRight(squashed[i:], ".")
	}
	return squashed
}

func bannerCount(screenText, key string) int {
	if key == "" {
		return 0
	}
	return strings.Count(squash(screenText), key)
}

func (t *Table) RetainRuns(active []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prune(t.counts, active)
}

func prune[V any](m map[string]V, active []string) {
	for id := range m {
		if !slices.Contains(active, id) {
			delete(m, id)
		}
	}
}

func (t *Table) Sighting(runID, screenText, notice string, allBanners []string) Sighting {
	key := bannerKey(notice)
	now := bannerCount(screenText, key)
	t.mu.Lock()
	defer t.mu.Unlock()
	seen, ok := t.counts[runID]
	if !ok {
		first := map[string]int{}
		for _, b := range allBanners {
			first[bannerKey(b)] = bannerCount(screenText, bannerKey(b))
		}
		t.counts[runID] = first
		return FirstRead
	}
	before := seen[key]
	seen[key] = now
	if now > before {
		return New
	}
	return Old
}

func IsHistory(s Sighting, turnInFlight bool) bool {
	switch s {
	case Old:
		return true
	case FirstRead:
		return !turnInFlight
	case New:
		return false
	}
	return false
}

func (t *Table) alreadySeen(runID, screenText, notice string) bool {
	key := bannerKey(notice)
	t.mu.Lock()
	defer t.mu.Unlock()
	before, ok := t.counts[runID][key]
	return ok && bannerCount(screenText, key) <= before
}

func (t *Table) FallbackHit(runID, screenText string, inFresh, onScreen []string) (string, bool) {
	headroom := StatusLineSaysHeadroom(screenText)
	for _, b := range slices.Concat(inFresh, onScreen) {
		if (!headroom || screen.IsSpendLimit(b)) && !t.alreadySeen(runID, screenText, b) {
			return b, true
		}
	}
	return "", false
}

func StatusLineSaysHeadroom(screenText string) bool {
	lines := rustLines(screenText)
	bannerAt := rposition(lines, func(l string) bool { return strings.Contains(asciiLower(l), "hit your usage limit") })
	if bannerAt < 0 {
		return false
	}
	statusAt := rposition(lines, isStatusLine)
	if statusAt < 0 || statusAt <= bannerAt {
		return false
	}
	q, ok := codexstatus.ParseStatusQuota(lines[statusAt])
	if !ok {
		return false
	}
	fiveOK := q.FiveHourLeft != nil && *q.FiveHourLeft > 0
	weeklyOK := q.WeeklyLeft == nil || *q.WeeklyLeft > 0
	return fiveOK && weeklyOK
}

func isStatusLine(line string) bool {
	l := strings.TrimSpace(line)
	return strings.Contains(l, "·") && strings.Contains(l, "% left")
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func rposition(lines []string, f func(string) bool) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if f(lines[i]) {
			return i
		}
	}
	return -1
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
