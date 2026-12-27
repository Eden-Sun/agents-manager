package voicecall

import (
	"context"
	"slices"
	"strings"
	"time"
)

const (
	NoticeReady = "ready"

	WhoUser   = "user"
	WhoClaude = "claude"

	introLead   = 400 * time.Millisecond
	introHeard  = 3 * time.Second
	keptEntries = 40
)

type MeetingCall struct {
	Intro func() [][]byte
}

type Said struct {
	Who   string
	Text  string
	Intro bool
}

type Introducer interface {
	Introduced(callID string, from, to time.Time)
}

type MeetingReservation struct {
	svc      *Service
	admitted bool
}

func (s *Service) ReserveMeeting() (*MeetingReservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.current != nil || s.meeting != nil {
		return nil, false
	}
	s.meeting = &MeetingReservation{svc: s}
	return s.meeting, true
}

func (r *MeetingReservation) Start(ctx context.Context, botID string, m MeetingCall) (*Call, *Link, *Refusal) {
	return r.svc.start(ctx, botID, r, &m)
}

func (r *MeetingReservation) Release() {
	s := r.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meeting == r {
		s.meeting = nil
	}
}

func (c *Call) introduce(ctx context.Context, dev Device) (ending, bool) {
	var frames [][]byte
	if c.meeting.Intro != nil {
		frames = c.meeting.Intro()
	}
	if len(frames) > 0 {
		if end, stop := c.pause(ctx, dev, introLead); stop {
			return end, true
		}
		from := time.Now()
		c.mu.Lock()
		c.intro, c.introUntil = slices.Clone(frames), from.Add(time.Duration(len(frames))*frameTime+introHeard)
		c.mu.Unlock()
		for playing := true; playing; {
			if end, stop := c.pause(ctx, dev, frameTime); stop {
				return end, true
			}
			c.mu.Lock()
			playing = len(c.intro) > 0
			c.mu.Unlock()
		}
		now := time.Now()
		c.mu.Lock()
		c.introUntil = now.Add(introHeard)
		c.mu.Unlock()
		if t, ok := c.s.Talk.(Introducer); ok {
			t.Introduced(c.ID, from, now)
		}
	}
	c.trace.mark(stepIntroduced)
	return ending{}, false
}

func (c *Call) introFrame() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.intro) == 0 {
		return nil, false
	}
	f := c.intro[0]
	c.intro = c.intro[1:]
	return f, true
}

func (c *Call) followScreen(ctx context.Context, before []Said) {
	heard := heardTalk{known: before, shown: before}
	t := time.NewTicker(c.s.Timing.Talk)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if err != nil {
			continue
		}
		fresh := heard.next(readTalk(screen))
		c.mu.Lock()
		for _, said := range fresh {
			if said.Who == WhoUser && time.Now().Before(c.introUntil) {
				said.Intro = true
				if len(c.intro) == 0 {
					c.introUntil = time.Time{}
				}
			}
			c.sendLocked(said)
		}
		c.mu.Unlock()
	}
}

func readTalk(screen string) []Said {
	var out []Said
	open := false
	for _, l := range strings.Split(screen, "\n") {
		l = strings.TrimRight(strings.ReplaceAll(l, "\u00a0", " "), " \r")
		user, isUser := strings.CutPrefix(l, "User (voice):")
		claude, isClaude := strings.CutPrefix(l, "Claude (voice):")
		switch {
		case isUser:
			out, open = append(out, Said{Who: WhoUser, Text: strings.TrimSpace(user)}), true
		case isClaude:
			out, open = append(out, Said{Who: WhoClaude, Text: strings.TrimSpace(claude)}), true
		case strings.TrimSpace(l) == "" || strings.HasPrefix(l, "─") || strings.HasPrefix(l, "❯"):
			open = false
		case open:
			last := &out[len(out)-1]
			last.Text = joinWrapped(last.Text, strings.TrimSpace(l))
		}
	}
	return slices.DeleteFunc(out, func(s Said) bool { return s.Text == "" })
}

func joinWrapped(a, b string) string {
	if a == "" || b == "" || a[len(a)-1] >= 0x80 || b[0] >= 0x80 {
		return a + b
	}
	return a + " " + b
}

type heardTalk struct{ known, shown []Said }

func (h *heardTalk) next(shown []Said) []Said {
	kept := matches(h.known, shown)
	last := -1
	for i, k := range kept {
		if k >= 0 {
			last = i
		}
	}
	var fresh []Said
	for i, said := range shown {
		same := func(o Said) bool { return o == said }
		switch {
		case kept[i] >= 0:
			h.known[kept[i]] = said
			continue
		case i < last && slices.ContainsFunc(h.known, same):
			continue
		case count(shown[:i+1], said) <= count(h.shown, said):
			continue
		}
		fresh = append(fresh, said)
	}
	h.shown = shown
	h.known = append(h.known, fresh...)
	h.known = slices.Clone(h.known[max(0, len(h.known)-keptEntries):])
	return fresh
}

func count(in []Said, said Said) (n int) {
	for _, s := range in {
		if s == said {
			n++
		}
	}
	return n
}

func matches(known, shown []Said) []int {
	grown := func(k, s int) bool {
		return known[k].Who == shown[s].Who && strings.HasPrefix(shown[s].Text, known[k].Text)
	}
	best := make([][]int, len(known)+1)
	for k := range best {
		best[k] = make([]int, len(shown)+1)
	}
	for k := range known {
		for s := range shown {
			best[k+1][s+1] = max(best[k][s+1], best[k+1][s])
			if grown(k, s) {
				best[k+1][s+1] = max(best[k+1][s+1], best[k][s]+1)
			}
		}
	}
	out := make([]int, len(shown))
	for s := range out {
		out[s] = -1
	}
	for k, s := len(known), len(shown); k > 0 && s > 0; {
		switch {
		case best[k][s] == best[k][s-1]:
			s--
		case best[k][s] == best[k-1][s]:
			k--
		default:
			k, s = k-1, s-1
			out[s] = k
		}
	}
	return out
}
