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
	Joined   bool      `json:"joined"`
	Notified bool      `json:"notified"`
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

func (a *agenda) find(bot, id string, now time.Time) *appointment {
	if a.bot == bot && now.Before(a.until) {
		for i := range a.items {
			v := &a.items[i]
			if v.ID == id && now.Before(v.End) {
				return v
			}
		}
	}
	return nil
}

func (a *agenda) due(bot, id string, now time.Time) bool {
	v := a.find(bot, id, now)
	t := a.ticks[bot+"/"+id]
	return v != nil && *v.Guest && t.Auto && !t.Joined && !now.Before(v.Start.Add(-time.Minute))
}

func (s *Service) replaceUpcoming(bot string, list []appointment) (any, error) {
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
	now := time.Now()
	a := &s.agenda
	next := maps.Clone(a.ticks)

	join := []string{}
	delay := 300
	failures := map[string]string{}
	var notices []string
	for _, v := range list {
		k := bot + "/" + v.ID
		if !now.Before(v.End) {
			delete(next, k)
			continue
		}
		t := next[k]
		t.Start, t.End = v.Start, v.End
		if !t.Joined && !t.Notified && v.Start.Sub(now) <= 30*time.Minute && s.cfg.Notify != nil {
			notices = append(notices, v.ID)
			t.Notified = true
		}
		if t.Auto || t.Notified || t.Joined || t.Role == "b" {
			next[k] = t
		}
		if !t.Joined && *v.Guest && v.Start.Sub(now) <= 10*time.Minute {
			delay = min(delay, 60)
		}
		if t.Auto && !t.Joined && v.Start.Sub(now) <= 2*time.Minute {
			delay = 20
		}
		if why := a.failures[k]; why != "" {
			failures[k] = why
		}
	}
	if err := s.saveTicks(next); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	a.bot, a.items, a.until, a.failures = bot, list, now.Add(freshFor), failures
	for _, v := range list {
		if a.due(bot, v.ID, now) {
			join = append(join, v.ID)
		}
	}
	s.changedUpcoming(bot)
	s.mu.Unlock()
	for _, id := range notices {
		s.cfg.Notify(bot, id)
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
		return s.replaceUpcoming(bot, b.Meetings)
	}
	var body struct {
		Auto *bool   `json:"auto"`
		Role *string `json:"role"`
	}
	if r.Method == http.MethodPut && (!decode(w, r, &body) || (body.Auto == nil && body.Role == nil)) {
		return nil, ErrInvalid
	}
	if body.Role != nil && *body.Role != "a" && *body.Role != "b" {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	a := &s.agenda
	if body.Auto != nil || body.Role != nil {
		id := r.PathValue("meeting")
		v := a.find(bot, id, now)
		k := bot + "/" + id
		t := a.ticks[k]
		if v == nil || t.Joined {
			return nil, ErrState
		}
		t.Start, t.End = v.Start, v.End
		if body.Auto != nil {
			t.Auto = *body.Auto
		}
		if body.Role != nil {
			if *body.Role == "b" {
				t.Role = "b"
			} else {
				t.Role = ""
			}
		}
		next := maps.Clone(a.ticks)

		if !t.Auto && !t.Notified && t.Role == "" {
			delete(next, k)
		} else {
			next[k] = t
		}
		if err := s.saveTicks(next); err != nil {
			return nil, err
		}
		delete(a.failures, k)
		if r := s.current; !t.Auto && r != nil && r.view.BotID == bot && r.upcoming == id && !r.view.Ready {
			s.leave(r, "cancelled", nil)
		}
		s.changedUpcoming(bot)
	}
	if a.bot != bot || !now.Before(a.until) {
		return map[string]any{"meetings": nil}, nil
	}
	items := []any{}
	for _, v := range a.items {
		k := bot + "/" + v.ID
		t := a.ticks[k]
		if !now.Before(v.End) || t.Joined {
			continue
		}
		items = append(items, struct {
			appointment
			Auto    bool   `json:"auto"`
			Role    string `json:"role"`
			Failure string `json:"failure,omitempty"`
		}{v, t.Auto, t.roleID(), a.failures[k]})
	}
	return map[string]any{"meetings": items, "valid_until": a.until}, nil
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
	s.mu.Lock()
	approved := s.agenda.due(r.view.BotID, r.upcoming, time.Now())
	s.mu.Unlock()
	if !approved || !s.cfg.Entry(r.ctx, r.view.BotID) {
		return coded{"meeting_not_due"}
	}
	j := s.cfg.Joiner
	seen := j.State()
	if !bounded(r.ctx, time.Second, func(ctx context.Context) error { return j.SetGates(ctx, true, true, seen.Closings) }) {
		return coded{"connection_lost"}
	}
	v := s.applyPage(r, j.State(), &Press{Listen: true, Speak: SpeakCalled})
	if !v.Listen || v.Speak != SpeakCalled {
		return coded{"connection_lost"}
	}
	s.mu.Lock()
	if r.ctx.Err() != nil || !s.agenda.due(r.view.BotID, r.upcoming, time.Now()) {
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
