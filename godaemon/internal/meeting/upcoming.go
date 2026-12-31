package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const freshFor = 15 * time.Minute

const baselineKey = "/"

const seenRoom = 896

const seenKeep = 30 * 24 * time.Hour

var eventID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.:@+-]{0,191}$`)
var errNotDue = errors.New("meeting_not_due")

type appointment struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Guest *bool     `json:"guest"`
}

type tick struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Auto     bool      `json:"auto"`
	Role     string    `json:"role,omitempty"`
	Silent   bool      `json:"silent,omitempty"`
	Joined   bool      `json:"joined"`
	Notified bool      `json:"notified"`

	GuestWarned bool `json:"guest_warned,omitempty"`
	Skipped     bool `json:"skipped,omitempty"`
}

func (t tick) idle() bool {
	return !t.Auto && !t.Notified && !t.Joined && !t.Skipped && t.Role == ""
}

func seenMark(start, end time.Time) tick {
	return tick{Start: start, End: end.Add(seenKeep)}
}

func skipped(ticks map[string]tick, id string) bool {
	return slices.ContainsFunc(tickBots(ticks, id), func(b string) bool { return ticks[b+"/"+id].Skipped })
}

func (t tick) roleID() string {
	if t.Role == "b" {
		return "b"
	}
	return "a"
}

type agenda struct {
	bot      string
	until    time.Time
	items    []appointment
	ticks    map[string]tick
	failures map[string]string
	expiry   *time.Timer
}

func (s *Service) tickPath() string { return filepath.Join(s.cfg.Dir, "upcoming.json") }

func (s *Service) loadTicks() error {
	data, err := os.ReadFile(s.tickPath())
	if errors.Is(err, os.ErrNotExist) {
		s.agenda.ticks = make(map[string]tick)
		return nil
	}
	if err != nil || json.Unmarshal(data, &s.agenda.ticks) != nil || s.agenda.ticks == nil {
		return ErrCleanup
	}
	s.expireTicks()
	return nil
}

func (s *Service) saveTicks(next map[string]tick) error {
	if maps.Equal(s.agenda.ticks, next) {
		return nil
	}
	if len(next) > 1024 {
		return ErrInvalid
	}
	data, err := json.Marshal(next)
	if err != nil || os.MkdirAll(s.cfg.Dir, 0700) != nil || localfs.New().WriteFileAtomic(context.Background(), s.tickPath(), data, 0600) != nil {
		return ErrCleanup
	}
	s.agenda.ticks = next
	s.scheduleExpiry()
	return nil
}

func (s *Service) scheduleExpiry() {
	a := &s.agenda
	if a.expiry != nil {
		a.expiry.Stop()
	}
	var first time.Time
	for _, v := range a.ticks {
		if first.IsZero() || v.End.Before(first) {
			first = v.End
		}
	}
	if !first.IsZero() && !s.closed {
		a.expiry = time.AfterFunc(time.Until(first), func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.closed {
				s.expireTicks()
			}
		})
	}
}

func (s *Service) expireTicks() {
	next := maps.Clone(s.agenda.ticks)
	now := time.Now()
	maps.DeleteFunc(next, func(_ string, v tick) bool { return !now.Before(v.End) })
	if len(next) == len(s.agenda.ticks) {
		s.scheduleExpiry()
		return
	}
	if err := s.saveTicks(next); err != nil {
		slog.Warn("meeting: could not expire approvals")
	}
}

func (s *Service) changedUpcoming(bot string) {
	_ = s.cfg.Emit(context.Background(), "meeting_upcoming", map[string]string{"bot_id": bot})
}

func (a *agenda) find(id string, now time.Time) *appointment {
	if a.bot != "" && now.Before(a.until) {
		for i := range a.items {
			v := &a.items[i]
			if v.ID == id && now.Before(v.End) {
				return v
			}
		}
	}
	return nil
}

func joinedIn(ticks map[string]tick, id string) bool {
	suffix := "/" + id
	for k, t := range ticks {
		if t.Joined && strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func (a *agenda) anyJoined(id string) bool { return joinedIn(a.ticks, id) }

func (a *agenda) due(bot, id string, now time.Time, lead time.Duration) bool {
	v := a.find(id, now)
	t := a.ticks[bot+"/"+id]
	return v != nil && !a.anyJoined(id) && !skipped(a.ticks, id) && *v.Guest && t.Auto && !t.Joined && !now.Before(v.Start.Add(-lead))
}

func guestWarned(ticks map[string]tick, id string) bool {
	return slices.ContainsFunc(tickBots(ticks, id), func(b string) bool { return ticks[b+"/"+id].GuestWarned })
}

func tickBots(ticks map[string]tick, id string) []string {
	suffix := "/" + id
	seen := map[string]bool{}
	bots := []string{}
	for k := range ticks {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		b := strings.TrimSuffix(k, suffix)
		if b != "" && !seen[b] {
			seen[b] = true
			bots = append(bots, b)
		}
	}
	slices.Sort(bots)
	return bots
}

func (s *Service) replaceUpcoming(ctx context.Context, bot string, list []appointment) (any, error) {
	if list == nil || len(list) > 128 {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	for _, v := range list {
		if !eventID.MatchString(v.ID) || seen[v.ID] || v.Guest == nil || len(v.Title) > 512 || strings.TrimSpace(v.Title) == "" || v.Start.IsZero() || !v.End.After(v.Start) {
			return nil, ErrInvalid
		}
		seen[v.ID] = true
	}
	slices.SortStableFunc(list, func(x, y appointment) int { return x.Start.Compare(y.Start) })
	s.mu.Lock()
	a := &s.agenda
	candidates := map[string]bool{}
	for k := range a.ticks {
		if b, _, ok := strings.Cut(k, "/"); ok && b != "" {
			candidates[b] = true
		}
	}
	s.mu.Unlock()
	allowed := map[string]bool{bot: true}
	for b := range candidates {
		allowed[b] = s.cfg.Entry(ctx, b)
	}
	lead := s.leadTime()
	autoNew := s.cfg.AutoJoinNew != nil && s.cfg.AutoJoinNew()
	s.mu.Lock()
	now := time.Now()
	next := maps.Clone(a.ticks)
	_, baselined := next[baselineKey]
	next[baselineKey] = tick{End: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}

	join := []string{}
	delay := 300
	failures := map[string]string{}
	var notices []string
	type guestNotice struct {
		bot, id string
		atLead  bool
	}
	var guestNotices []guestNotice
	closed := []string{}
	for _, v := range list {
		suffix := "/" + v.ID
		if !now.Before(v.End) {
			if _, ok := next[suffix]; ok {
				next[suffix] = seenMark(v.Start, v.End)
			}
			for k := range next {
				if k != suffix && strings.HasSuffix(k, suffix) {
					delete(next, k)
				}
			}
			continue
		}
		_, seen := next[suffix]
		fresh := !seen && len(tickBots(next, v.ID)) == 0
		if seen || len(next) < seenRoom {
			next[suffix] = seenMark(v.Start, v.End)
			if autoNew && baselined && fresh && v.Start.After(now) {
				next[bot+suffix] = tick{Start: v.Start, End: v.End, Auto: true}
			}
		}
		for _, b := range tickBots(next, v.ID) {
			k := b + suffix
			t := next[k]
			t.Start, t.End = v.Start, v.End
			next[k] = t
		}
		if skipped(next, v.ID) {
			continue
		}
		k := bot + suffix
		t := next[k]
		if !t.Joined && !t.Notified && v.Start.Sub(now) <= 30*time.Minute && s.cfg.Notify != nil {
			warn := ""
			due := !now.Before(v.Start.Add(-lead))
			if !*v.Guest && s.cfg.NotifyGuest != nil {
				for _, b := range tickBots(next, v.ID) {
					if allowed[b] && next[b+suffix].Auto {
						warn = b
						break
					}
				}
			}
			if warn != "" {
				if !due {
					guestNotices = append(guestNotices, guestNotice{warn, v.ID, false})
				}
			} else {
				notices = append(notices, v.ID)
			}
			t.Notified = true
		}
		if t.Auto || t.Notified || t.Joined || t.Role == "b" {
			next[k] = t
		}
		if !joinedIn(next, v.ID) {
			if *v.Guest && v.Start.Sub(now) <= max(10*time.Minute, lead+5*time.Minute) {
				delay = min(delay, 60)
			}
			for _, b := range tickBots(next, v.ID) {
				if !allowed[b] {
					continue
				}
				bt := next[b+suffix]
				if bt.Auto && !bt.Joined {
					if v.Start.Sub(now) <= lead+time.Minute {
						delay = 20
					}
					switch {
					case now.Before(v.Start.Add(-lead)):
					case *v.Guest:
						if !slices.Contains(join, v.ID) {
							join = append(join, v.ID)
						}
					default:
						closed = append(closed, b+suffix)
						if !guestWarned(next, v.ID) && s.cfg.NotifyGuest != nil {
							bt.GuestWarned = true
							next[b+suffix] = bt
							guestNotices = append(guestNotices, guestNotice{b, v.ID, true})
						}
					}
				}
			}
		}
	}
	for key, why := range a.failures {
		for _, v := range list {
			if why != "guest_disabled" && now.Before(v.End) && strings.HasSuffix(key, "/"+v.ID) {
				failures[key] = why
			}
		}
	}
	for _, key := range closed {
		failures[key] = "guest_disabled"
	}
	if err := s.saveTicks(next); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	a.bot, a.items, a.until, a.failures = bot, list, now.Add(freshFor), failures
	s.changedUpcoming(bot)
	s.mu.Unlock()
	for _, id := range notices {
		s.cfg.Notify(bot, id)
	}
	for _, n := range guestNotices {
		s.cfg.NotifyGuest(n.bot, n.id, n.atLead)
	}
	return map[string]any{"join": join, "next_seconds": delay}, nil
}

func (s *Service) upcoming(r *http.Request, w http.ResponseWriter, bot string) (any, error) {
	if !s.cfg.Entry(r.Context(), bot) {
		return nil, ErrNotEntry
	}
	if r.Pattern == "PUT /api/bots/{id}/meeting/upcoming" {
		var b struct{ Meetings []appointment }
		if !decode(w, r, &b) {
			return nil, ErrInvalid
		}
		if !s.isLead(r.Context(), bot) {
			return nil, ErrNotEntry
		}
		return s.replaceUpcoming(r.Context(), bot, b.Meetings)
	}
	var body struct {
		Auto    *bool   `json:"auto"`
		Role    *string `json:"role"`
		Silent  *bool   `json:"silent"`
		Skipped *bool   `json:"skipped"`
	}
	isPut := r.Method == http.MethodPut
	if isPut && (!decode(w, r, &body) || (body.Auto == nil && body.Role == nil && body.Silent == nil && body.Skipped == nil)) {
		return nil, ErrInvalid
	}
	if body.Role != nil && *body.Role != "a" && *body.Role != "b" {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	uploader := s.agenda.bot
	candidates := map[string]bool{}
	for k := range s.agenda.ticks {
		if b, _, ok := strings.Cut(k, "/"); ok && b != "" {
			candidates[b] = true
		}
	}
	s.mu.Unlock()
	lead := s.leadTime()
	uploaderOK := uploader != "" && s.isLead(r.Context(), uploader)
	allowed := map[string]bool{}
	for b := range candidates {
		allowed[b] = s.cfg.Entry(r.Context(), b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	a := &s.agenda
	if uploader == "" || !uploaderOK || !now.Before(a.until) {
		if isPut {
			return nil, ErrState
		}
		return map[string]any{"meetings": nil}, nil
	}
	replacedBot := ""
	if isPut {
		id := r.PathValue("meeting")
		v := a.find(id, now)
		if v == nil || a.anyJoined(id) {
			return nil, ErrState
		}
		skip := body.Skipped != nil && *body.Skipped
		approves := body.Auto != nil && *body.Auto || body.Silent != nil && *body.Silent
		if approves && (skip || skipped(a.ticks, id)) {
			return nil, ErrState
		}
		k := bot + "/" + id
		next := maps.Clone(a.ticks)
		t := next[k]
		t.Start, t.End = v.Start, v.End
		next["/"+id] = seenMark(v.Start, v.End)
		if body.Auto != nil {
			t.Auto = *body.Auto
			if body.Silent == nil {
				t.Silent = false
			}
		}
		if body.Silent != nil {
			t.Silent = *body.Silent
		}
		if body.Role != nil {
			if *body.Role == "b" {
				t.Role = "b"
			} else {
				t.Role = ""
			}
		}
		var cleared []string
		if body.Auto != nil && *body.Auto {
			for _, b := range tickBots(next, id) {
				if b == bot {
					continue
				}
				otherKey := b + "/" + id
				ot := next[otherKey]
				if !ot.Auto {
					continue
				}
				ot.Auto = false
				if ot.idle() {
					delete(next, otherKey)
				} else {
					next[otherKey] = ot
				}
				cleared = append(cleared, b)
				if allowed[b] && replacedBot == "" {
					replacedBot = b
				}
			}
		}
		var restored []string
		if body.Skipped != nil {
			for _, b := range tickBots(next, id) {
				if b == bot {
					continue
				}
				otherKey := b + "/" + id
				ot := next[otherKey]
				ot.Skipped = false
				if skip {
					ot.Auto, ot.Silent = false, false
				}
				if ot.idle() {
					delete(next, otherKey)
				} else {
					next[otherKey] = ot
				}
				if skip {
					cleared = append(cleared, b)
				} else {
					restored = append(restored, b)
				}
			}
			t.Skipped = skip
			if skip {
				t.Auto, t.Silent = false, false
			}
		}
		if t.idle() {
			delete(next, k)
		} else {
			next[k] = t
		}
		if err := s.saveTicks(next); err != nil {
			return nil, err
		}
		for _, b := range cleared {
			delete(a.failures, b+"/"+id)
			if cur := s.current; cur != nil && cur.view.BotID == b && cur.upcoming == id && !cur.view.Ready {
				s.leave(cur, "cancelled", nil)
			}
			s.changedUpcoming(b)
		}
		delete(a.failures, k)
		if !t.Auto {
			if cur := s.current; cur != nil && cur.view.BotID == bot && cur.upcoming == id && !cur.view.Ready {
				s.leave(cur, "cancelled", nil)
			}
		}
		for _, b := range restored {
			s.changedUpcoming(b)
		}
		s.changedUpcoming(bot)
	}
	items := []any{}
	for _, v := range a.items {
		k := bot + "/" + v.ID
		t := a.ticks[k]
		if !now.Before(v.End) || a.anyJoined(v.ID) {
			continue
		}
		autoBot := ""
		if !t.Auto {
			for _, b := range tickBots(a.ticks, v.ID) {
				if b == bot || !allowed[b] {
					continue
				}
				if bt := a.ticks[b+"/"+v.ID]; bt.Auto && !bt.Joined {
					autoBot = b
					break
				}
			}
		}
		items = append(items, struct {
			appointment
			Auto      bool      `json:"auto"`
			Role      string    `json:"role"`
			Silent    bool      `json:"silent,omitempty"`
			AutoBotID string    `json:"auto_bot_id,omitempty"`
			Failure   string    `json:"failure,omitempty"`
			Skipped   bool      `json:"skipped"`
			JoinAt    time.Time `json:"join_at"`
		}{v, t.Auto, t.roleID(), t.Silent, autoBot, a.failures[k], skipped(a.ticks, v.ID), v.Start.Add(-lead).Truncate(time.Second)})
	}
	out := map[string]any{"meetings": items, "valid_until": a.until}
	if replacedBot != "" {
		out["replaced_bot_id"] = replacedBot
	}
	return out, nil
}

func (s *Service) markUpcoming(r *session, joined bool, why string) error {
	k := r.view.BotID + "/" + r.upcoming
	a := &s.agenda
	if a.ticks[k].Joined {
		return nil
	}
	if joined {
		next := maps.Clone(a.ticks)
		if t, ok := next[k]; ok {
			t.Joined = true
			next[k] = t
			if err := s.saveTicks(next); err != nil {
				return err
			}
		}
	}
	if why != "cancelled" {
		a.failures[k] = why
	}
	s.changedUpcoming(r.view.BotID)
	return nil
}

func (s *Service) waitTurn(r *session) bool {
	ctx, cancel := context.WithTimeout(r.ctx, 90*time.Second)
	defer cancel()
	for s.cfg.Working != nil && s.cfg.Working(ctx, r.view.BotID) {
		select {
		case <-ctx.Done():
			s.fail(r, coded{"meeting_turn_timeout"})
			return false
		case <-time.After(time.Second):
		}
	}
	return r.ctx.Err() == nil
}

func (s *Service) openApproved(r *session, call Call) error {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	lead := s.leadTime()
	s.mu.Lock()
	approved := s.agenda.due(r.view.BotID, r.upcoming, time.Now(), lead)
	silent := s.agenda.ticks[r.view.BotID+"/"+r.upcoming].Silent
	s.mu.Unlock()
	if !approved || !s.cfg.Entry(r.ctx, r.view.BotID) {
		return coded{"meeting_not_due"}
	}
	j := s.cfg.Joiner
	seen := j.State()
	if !silent && !bounded(r.ctx, time.Second, func(ctx context.Context) error { return j.SetGates(ctx, true, true, seen.Closings) }) {
		return coded{"connection_lost"}
	}
	if !silent {
		v := s.applyPage(r, j.State(), &Press{Listen: true, Speak: SpeakCalled})
		if !v.Listen || v.Speak != SpeakCalled {
			return coded{"connection_lost"}
		}
	}
	s.mu.Lock()
	if r.ctx.Err() != nil || !s.agenda.due(r.view.BotID, r.upcoming, time.Now(), lead) {
		s.mu.Unlock()
		return coded{"meeting_not_due"}
	}
	err := s.markUpcoming(r, true, "")
	s.mu.Unlock()
	if err != nil {
		return coded{"cleanup_failed"}
	}
	s.ready(r, call)
	return nil
}
