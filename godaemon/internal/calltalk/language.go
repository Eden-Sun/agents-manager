package calltalk

import (
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	unheardState  = "dropped"
	unheardReason = "language_rule"
	unheardLate   = 3 * time.Second
)

type languageSpan struct {
	from, to         time.Time
	found            bool
	muteFrom, muteTo time.Time
}

func (r *Record) markLanguage(rule *languageSpan) bool {
	if rule == nil {
		return false
	}
	next := slices.Clone(r.Lines)
	for n, l := range next {
		at, ok := parseTime(l.At)
		if rule.found || !ok || l.Who != WhoUser || at.Before(rule.from.Add(-edge)) || at.After(rule.to.Add(introline.Late)) {
			continue
		}
		if introline.IsLanguage(l.Text) {
			next[n].Who, next[n].Speaker, rule.found = WhoAGM, "", true
		} else if rest, glued := introline.AfterLanguage(l.Text); glued {
			next[n].Text, rule.found = rest, true
		}
	}
	for n := range next {
		if next[n].DeliveryReason == unheardReason {
			next[n].Delivery, next[n].DeliveryReason = "", ""
		}
	}
	if !rule.muteTo.IsZero() {
		rule.markReply(next)
	}
	changed := !slices.Equal(next, r.Lines)
	r.Lines = next
	return changed
}

func (rule *languageSpan) markReply(lines []Line) {
	for n, l := range lines {
		at, ok := parseTime(l.At)
		if !ok || l.Who == WhoAGM || at.Before(rule.from.Add(-edge)) {
			continue
		}
		if l.Who == WhoClaude && !at.Before(rule.muteFrom.Add(-edge)) && !at.After(rule.muteTo.Add(unheardLate)) {
			lines[n].Delivery, lines[n].DeliveryReason = unheardState, unheardReason
		}
		return
	}
}

func (r *Recorder) language(callID string, edit func(*languageSpan)) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rule == nil {
		s.rule = &languageSpan{}
	}
	edit(s.rule)
	s.unsaved = s.rec.markLanguage(s.rule) || s.unsaved
}

func (r *Recorder) Ruled(callID string, from, to time.Time) {
	r.language(callID, func(l *languageSpan) { l.from, l.to = from, to })
}

func (r *Recorder) Unheard(callID string, from, to time.Time) {
	r.language(callID, func(l *languageSpan) { l.muteFrom, l.muteTo = from, to })
}
