package calltalk

import (
	"slices"
	"time"
)

const (
	speakerWindow   = 30 * time.Second
	speakerMaxOpen  = 30 * time.Second
	speakerMaxSpans = 2000
)

type SpeakerSpan struct {
	Name string
	From time.Time
	Seen time.Time
	To   time.Time
}

type SpeakerTimeline struct {
	spans []SpeakerSpan
}

func (t *SpeakerTimeline) Start(name string, at time.Time) {
	if name == "" || at.IsZero() {
		return
	}
	for i := len(t.spans) - 1; i >= 0; i-- {
		if t.spans[i].Name == name && t.spans[i].To.IsZero() {
			if at.After(t.spans[i].Seen) {
				t.spans[i].Seen = at
			}
			return
		}
	}
	t.spans = append(t.spans, SpeakerSpan{Name: name, From: at, Seen: at})
	if len(t.spans) > speakerMaxSpans {
		t.spans = t.spans[len(t.spans)-speakerMaxSpans:]
	}
}

func (t *SpeakerTimeline) Stop(name string, at time.Time) {
	if name == "" || at.IsZero() {
		return
	}
	for i := len(t.spans) - 1; i >= 0; i-- {
		if t.spans[i].Name == name && t.spans[i].To.IsZero() {
			if at.Before(t.spans[i].From) {
				t.spans[i].To = t.spans[i].From
			} else {
				t.spans[i].To = at
			}
			return
		}
	}
}

func (t *SpeakerTimeline) CloseAll(at time.Time) {
	if at.IsZero() {
		return
	}
	for i := range t.spans {
		if t.spans[i].To.IsZero() {
			if at.Before(t.spans[i].From) {
				t.spans[i].To = t.spans[i].From
			} else {
				t.spans[i].To = at
			}
		}
	}
}

func (t *SpeakerTimeline) Reset(at time.Time) { t.CloseAll(at) }

func (t *SpeakerTimeline) Len() int { return len(t.spans) }

func (t *SpeakerTimeline) Names() []string {
	var names []string
	for _, s := range t.spans {
		if !slices.Contains(names, s.Name) {
			names = append(names, s.Name)
		}
	}
	return names
}

func SpeakerWindow(at, prevAt time.Time) (from, to time.Time) {
	to = at
	from = at.Add(-speakerWindow)
	if !prevAt.IsZero() && prevAt.Before(at) && prevAt.After(from) {
		from = prevAt
	}
	return from, to
}

func (t *SpeakerTimeline) Attribute(from, to time.Time) string {
	if t == nil || len(t.spans) == 0 || !to.After(from) {
		return ""
	}
	totals := make(map[string]time.Duration)
	for _, s := range t.spans {
		end := s.To
		if end.IsZero() {
			end = to
			seen := s.Seen
			if seen.IsZero() {
				seen = s.From
			}
			if capEnd := seen.Add(speakerMaxOpen); capEnd.Before(end) {
				end = capEnd
			}
		}
		lo := s.From
		if from.After(lo) {
			lo = from
		}
		hi := end
		if to.Before(hi) {
			hi = to
		}
		if hi.After(lo) {
			totals[s.Name] += hi.Sub(lo)
		}
	}
	var bestName string
	var bestDur, secondDur time.Duration
	for name, dur := range totals {
		if dur > bestDur {
			secondDur = bestDur
			bestDur = dur
			bestName = name
		} else if dur > secondDur {
			secondDur = dur
		}
	}
	if bestDur <= 0 || secondDur >= time.Second || (secondDur > 0 && secondDur*4 >= bestDur) {
		return ""
	}
	return bestName
}

func (t *SpeakerTimeline) AttributeAt(at, prevAt time.Time) string {
	if t == nil || at.IsZero() {
		return ""
	}
	from, to := SpeakerWindow(at, prevAt)
	return t.Attribute(from, to)
}
