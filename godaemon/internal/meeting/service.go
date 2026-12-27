package meeting

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/entry"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest/limits"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	Briefing  = "briefing"
	Ready     = "ready"
	Joining   = "joining"
	InMeeting = "in_meeting"
	Leaving   = "leaving"
	Ended     = "ended"
	Failed    = "failed"
)

const longest = 4 * time.Hour

var (
	ErrWishesOpen   = errors.New("meeting_wishes_open")
	ErrBriefingLong = errors.New("briefing_too_long")
	ErrBriefingPass = errors.New("briefing_has_password")
	ErrBadLink      = errors.New("bad_link")
	ErrBadPassword  = errors.New("bad_password")
	ErrBusy         = errors.New("meeting_busy")
	ErrInvalid      = errors.New("invalid_meeting")
	ErrUnsupported  = errors.New("meeting_unsupported")
	ErrNotEntry     = errors.New("meeting_other_bot")
	ErrState        = errors.New("meeting_state")
	ErrCleanup      = errors.New("meeting_cleanup")
)

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Meeting struct {
	EndReason     string     `json:"end_reason,omitempty"`
	ID            string     `json:"id"`
	BotID         string     `json:"bot_id"`
	State         string     `json:"state"`
	Participants  *int       `json:"participants"`
	Listen        bool       `json:"listen"`
	Speak         string     `json:"speak"`
	Name          string     `json:"name"`
	Met           bool       `json:"met"`
	JoinedAt      *time.Time `json:"joined_at"`
	AloneUntil    *time.Time `json:"alone_until"`
	Reconnecting  bool       `json:"reconnecting"`
	Briefing      string     `json:"briefing,omitempty"`
	Wishes        []string   `json:"wishes,omitempty"`
	WishesHandled []int      `json:"wishes_handled"`
	Error         *Problem   `json:"error,omitempty"`
}

type Config struct {
	Host         string
	Name         func() (name string, sounds []string)
	RecoverGuest func(context.Context) bool
	Guest        Guest
	Joiner       Joiner
	Calls        *voicecall.Service
	Dir          string
	Entry        func(context.Context, string) bool
	Eligible     func(context.Context, string) bool
	Emit         func(context.Context, string, any) error
}

type Service struct {
	cfg         Config
	mu          sync.Mutex
	current     *session
	closed      bool
	retryDone   chan struct{}
	retryCancel context.CancelFunc
	seq         uint64
	quit        chan struct{}
}

type session struct {
	view     Meeting
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	timer    *time.Timer
	captions []Caption
	epoch    uint64
	voice    *voice
	gateMu   sync.Mutex
	expires  time.Time
	cleared  int
}

func (s *Service) publish(r *session) {
	_ = s.cfg.Emit(context.Background(), "meeting", r.view)
}

func (s *Service) Current() *Meeting {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil
	}
	v := s.current.view
	return &v
}

func (s *Service) Captions(after uint64) []Caption {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return []Caption{}
	}
	list := s.current.captions
	i := sort.Search(len(list), func(i int) bool { return list[i].Seq > after })
	return append([]Caption{}, list[i:]...)
}

func (s *Service) unavailable() error {
	if s.closed {
		return ErrBusy
	}
	r := s.current
	if r != nil && len(r.view.Wishes) > 0 {
		return ErrWishesOpen
	}
	if s.retryDone != nil {
		select {
		case <-s.retryDone:
		default:
			return ErrBusy
		}
	}
	if r == nil || r.view.State == Ready || r.view.State == Ended || r.view.State == Failed {
		return nil
	}
	return ErrBusy
}

func (s *Service) begin(bot, state string) *session {
	ctx, cancel := context.WithCancel(context.Background())
	name, sounds := "", []string(nil)
	if s.cfg.Name != nil {
		name, sounds = s.cfg.Name()
	}
	if name == "" {
		name = defaultName
	}
	r := &session{view: Meeting{ID: db.NewULID(), BotID: bot, State: state, Speak: SpeakOff, Name: name, WishesHandled: []int{}}, voice: newVoice(newNameMatcher(name, sounds)), ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.current = r
	return r
}

func (s *Service) Prepare(ctx context.Context, bot string) (Meeting, error) {
	if !s.cfg.Entry(ctx, bot) {
		return Meeting{}, ErrNotEntry
	}
	if !s.cfg.Eligible(ctx, bot) {
		return Meeting{}, ErrUnsupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.unavailable(); err != nil {
		return Meeting{}, err
	}
	r := s.begin(bot, Briefing)
	s.publish(r)
	go func() {
		var text string
		var err error
		defer func() {
			p := recover()
			s.mu.Lock()
			defer s.mu.Unlock()
			defer close(r.done)
			defer r.cancel()
			switch {
			case r.ctx.Err() != nil:
				r.view.State = Ended
			case p != nil || err != nil || strings.TrimSpace(text) == "":
				r.view.State = Failed
				r.view.Error = problem(err, "briefing_failed")
			default:
				r.view.State = Ready
				if chars := []rune(text); len(chars) > limits.MaxBriefingRunes {
					text = string(chars[:limits.MaxBriefingRunes])
				}
				r.view.Briefing = text
			}
			s.publish(r)
		}()
		text, err = s.cfg.Guest.Briefing(r.ctx, bot)
	}()
	return r.view, nil
}

type credentials struct{ link, password string }

func (c credentials) hide(text string) string { return entry.Hide(text, c.link, c.password) }

func (s *Service) Start(ctx context.Context, bot, link, password, brief string) (Meeting, error) {
	if !s.cfg.Entry(ctx, bot) {
		return Meeting{}, ErrNotEntry
	}
	brief = entry.Clean(brief)
	if utf8.RuneCountInString(brief) > limits.MaxBriefingRunes {
		return Meeting{}, ErrBriefingLong
	}
	switch {
	case !entry.Link(link):
		return Meeting{}, ErrBadLink
	case !entry.Password(password):
		return Meeting{}, ErrBadPassword
	case brief == "" || strings.Contains(brief, link):
		return Meeting{}, ErrInvalid
	case entry.HasPassword(brief, password):
		return Meeting{}, ErrBriefingPass
	}
	c := credentials{link, password}
	if !s.cfg.Eligible(ctx, bot) {
		return Meeting{}, ErrUnsupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.unavailable(); err != nil {
		return Meeting{}, err
	}
	slot, ok := s.cfg.Calls.ReserveMeeting()
	if !ok {
		return Meeting{}, ErrBusy
	}
	r := s.begin(bot, Joining)
	r.view.Briefing = brief
	r.timer = time.AfterFunc(longest, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.leave(r, "time_over", nil)
	})
	s.publish(r)
	go s.run(r, c, slot)
	return r.view, nil
}

func (s *Service) leave(r *session, reason string, problem *Problem) {
	if r.ctx.Err() != nil {
		return
	}
	s.tellJudged(r, true)
	r.view.Listen, r.view.Speak, r.view.AloneUntil, r.view.Reconnecting = false, SpeakOff, nil, false
	r.voice.set(SpeakOff, time.Now())
	r.view.State = Leaving
	r.view.Error = problem
	r.view.EndReason = reason
	if r.timer != nil {
		r.timer.Stop()
	}
	r.cancel()
	s.publish(r)
}

func (s *Service) Leave() (Meeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.current
	if r == nil {
		return Meeting{}, ErrState
	}
	if r.view.State == Ready {
		r.view.EndReason = "left_by_user"
		r.view.State = Ended
		r.view.Briefing = ""
		s.publish(r)
	} else {
		s.leave(r, "left_by_user", nil)
	}
	return r.view, nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.quit)
	}
	r := s.current
	if r != nil {
		s.leave(r, "daemon_stopping", nil)
	}
	s.mu.Unlock()
	if r != nil {
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	cancel, done := s.retryCancel, s.retryDone
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
