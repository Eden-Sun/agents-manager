package meeting

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/calltalk"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/entry"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	Joining   = "joining"
	InMeeting = "in_meeting"
	Leaving   = "leaving"
	Ended     = "ended"
	Failed    = "failed"
)

const (
	longest      = 4 * time.Hour
	prepareLimit = 10 * time.Second
)

var (
	ErrBadLink     = errors.New("bad_link")
	ErrBadPassword = errors.New("bad_password")
	ErrBusy        = errors.New("meeting_busy")
	ErrInvalid     = errors.New("invalid_meeting")
	ErrUnsupported = errors.New("meeting_unsupported")
	ErrNotEntry    = errors.New("meeting_other_bot")
	ErrState       = errors.New("meeting_state")
	ErrChanged     = errors.New("meeting_changed")
	ErrDeckChanged = errors.New("deck_changed")
	ErrCleanup     = errors.New("meeting_cleanup")

	ErrRepeatOff          = errors.New("repeat_speak_off")
	ErrRepeatWaiting      = errors.New("repeat_waiting")
	ErrRepeatStale        = errors.New("repeat_not_latest")
	ErrRepeatHeard        = errors.New("repeat_not_needed")
	ErrRepeatSpeaking     = errors.New("repeat_speaking")
	ErrRepeatReconnecting = errors.New("repeat_reconnecting")
	ErrRepeatUnavailable  = errors.New("repeat_unavailable")
)

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Meeting struct {
	EndReason    string     `json:"end_reason,omitempty"`
	ID           string     `json:"id"`
	BotID        string     `json:"bot_id"`
	State        string     `json:"state"`
	Ready        bool       `json:"ready"`
	Participants *int       `json:"participants"`
	Listen       bool       `json:"listen"`
	Speak        string     `json:"speak"`
	Gate         uint64     `json:"gate"`
	Name         string     `json:"name"`
	Title        string     `json:"title,omitempty"`
	Met          bool       `json:"met"`
	JoinedAt     *time.Time `json:"joined_at"`
	AloneUntil   *time.Time `json:"alone_until"`
	Reconnecting bool       `json:"reconnecting"`
	Slides       bool       `json:"slides,omitempty"`
	Error        *Problem   `json:"error,omitempty"`

	Presentation  string     `json:"presentation,omitempty"`
	QAUntil       *time.Time `json:"qa_until,omitempty"`
	FollowUpUntil *time.Time `json:"follow_up_until,omitempty"`
	RepeatSeq     uint64     `json:"repeat_seq,omitempty"`
}

type MeetingSlots interface {
	ReserveMeetingFor(ctx context.Context, botID string) (*voicecall.MeetingReservation, bool)
}

type Config struct {
	Working  func(context.Context, string) bool
	Notify   func(string, string)
	Notices  Notices
	Name     func() (name string, sounds []string)
	Style    func() string
	Role     func(id string) (name, style string, sounds []string, ok bool)
	Phone    Phone
	Joiner   Joiner
	Calls    MeetingSlots
	Dir      string
	GainDB   func() int
	Entry    func(context.Context, string) bool
	Lead     func(context.Context, string) bool
	Eligible func(context.Context, string) bool
	Emit     func(context.Context, string, any) error
	Slides   bool

	LeadMinutes func() int
	AutoJoinNew func() bool
	NotifyGuest func(bot, id string, atLead bool)

	Project func() string
	Member  func(context.Context, string) (project, name string, err error)
	Now     func() time.Time
}

type Service struct {
	agenda      agenda
	cfg         Config
	mu          sync.Mutex
	slideMu     sync.Mutex
	slideQueue  atomic.Pointer[slideEventQueue]
	current     *session
	closed      bool
	retryDone   chan struct{}
	retryCancel context.CancelFunc
	seq         uint64
	warming     *warming

	notices *courier
	deckMu  sync.Mutex
}

type session struct {
	upcoming    string
	startAt     time.Time
	style       string
	view        Meeting
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	timer       *time.Timer
	captions    []Caption
	epoch       uint64
	call        Call
	heard       []heard
	closings    uint64
	voice       *voice
	gateMu      sync.Mutex
	names       nameMatcher
	speakers    *calltalk.SpeakerTimeline
	spkMu       sync.Mutex
	pendingSpk  []SpeakerEvent
	spkSink     speakerSink
	lastUserAt  time.Time
	spkNoTiles  bool
	outGain     *gainStage
	startCalled bool
	pressed     bool
	qaTimer     *time.Timer
	followTimer *time.Timer

	marks  []marked
	slides *slidePages

	repeatTurn  uint64
	repeatTimer *time.Timer
	repeatStop  chan struct{}

	cue shareCue
}

func (s *Service) gainDB() int {
	if s.cfg.GainDB != nil {
		return s.cfg.GainDB()
	}
	return 0
}

func (s *Service) isLead(ctx context.Context, bot string) bool {
	if s.cfg.Lead != nil {
		return s.cfg.Lead(ctx, bot)
	}
	if s.cfg.Entry != nil {
		return s.cfg.Entry(ctx, bot)
	}
	return false
}

func (s *Service) leadTime() time.Duration {
	if s.cfg.LeadMinutes != nil {
		if n := s.cfg.LeadMinutes(); n >= 1 && n <= 15 {
			return time.Duration(n) * time.Minute
		}
	}
	return 5 * time.Minute
}

func (s *Service) publish(r *session) {
	if r.slides != nil && (r.view.State == Ended || r.view.State == Failed) {
		s.closeSlideShare(r, "meeting_ended", 0, slideControl{}, r.view.Presentation != "", r.view.Reconnecting)
		r.slides.clear()
	}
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
	if s.retryDone != nil {
		select {
		case <-s.retryDone:
		default:
			return ErrBusy
		}
	}
	if r == nil || r.view.State == Ended || r.view.State == Failed {
		return nil
	}
	return ErrBusy
}

func (s *Service) resolveRole(roleID string) (string, string, []string, bool) {
	if roleID == "" {
		roleID = "a"
	}
	if roleID != "a" && roleID != "b" {
		return "", "", nil, false
	}
	if s.cfg.Role != nil {
		name, style, sounds, ok := s.cfg.Role(roleID)
		if !ok {
			return "", "", nil, false
		}
		if name == "" {
			name = defaultName
		}
		return name, style, sounds, true
	}
	name, sounds := "", []string(nil)
	if s.cfg.Name != nil {
		name, sounds = s.cfg.Name()
	}
	if name == "" {
		if roleID == "b" {
			name = defaultNameB
		} else {
			name = defaultName
		}
	}
	style := ""
	if s.cfg.Style != nil {
		style = s.cfg.Style()
	}
	return name, style, sounds, true
}

func (s *Service) begin(bot, name, style string, sounds []string) *session {
	ctx, cancel := context.WithCancel(context.Background())
	names := newNameMatcher(name, sounds)
	r := &session{style: style, view: Meeting{ID: db.NewULID(), BotID: bot, State: Joining, Speak: SpeakOff, Name: name, Slides: s.cfg.Slides}, names: names, voice: newVoice(names), speakers: &calltalk.SpeakerTimeline{}, ctx: ctx, cancel: cancel, done: make(chan struct{}), outGain: newGainStage(s.gainDB()), slides: newSlidePages()}
	s.current = r
	if s.cfg.Slides {
		s.startSlidesQueue(r)
	} else {
		s.slideQueue.Store(nil)
	}
	return r
}

func (s *Service) Prepare(ctx context.Context, bot string) (bool, error) {
	s.mu.Lock()
	if s.warming == nil {
		s.warming = &warming{}
		s.warming.ctx, s.warming.cancel = context.WithCancel(context.Background())
	}
	warm := s.warming.ctx
	s.mu.Unlock()
	if !s.cfg.Entry(ctx, bot) {
		return false, ErrNotEntry
	}
	if !s.cfg.Eligible(ctx, bot) {
		return false, ErrUnsupported
	}
	s.mu.Lock()
	err := s.unavailable()
	s.mu.Unlock()
	if err != nil || warm.Err() != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(warm, prepareLimit)
	defer cancel()
	if err := s.cfg.Joiner.Prepare(ctx); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return false, nil
		}
		slog.Warn("meeting: the browser could not be started in advance; joining starts it", "error", err)
		return false, nil
	}
	return ctx.Err() == nil, nil
}

type warming struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *Service) Discard(ctx context.Context, bot string) error {
	if !s.cfg.Entry(ctx, bot) {
		return ErrNotEntry
	}
	s.discard()
	return nil
}

func (s *Service) discard() {
	s.mu.Lock()
	if s.warming != nil {
		s.warming.cancel()
		s.warming = nil
	}
	s.mu.Unlock()
	s.cfg.Joiner.Discard()
}

type credentials struct{ link, password string }

func (c credentials) hide(text string) string { return entry.Hide(text, c.link, c.password) }

func (s *Service) Start(ctx context.Context, bot, link, password string) (Meeting, error) {
	return s.start(ctx, bot, link, password, "", "")
}
func (s *Service) start(ctx context.Context, bot, link, password, upcoming, roleID string, called ...bool) (Meeting, error) {
	if !s.cfg.Entry(ctx, bot) {
		return Meeting{}, ErrNotEntry
	}
	switch {
	case !entry.Link(link):
		return Meeting{}, ErrBadLink
	case !entry.Password(password):
		return Meeting{}, ErrBadPassword
	}
	c := credentials{link, password}
	targetBot := bot
	lead := s.leadTime()
	if upcoming == "" {
		if !s.cfg.Eligible(ctx, bot) {
			return Meeting{}, ErrUnsupported
		}
	} else {
		callerIsLead := s.isLead(ctx, bot)
		s.mu.Lock()
		uploader := s.agenda.bot
		s.mu.Unlock()
		if uploader == "" || !s.isLead(ctx, uploader) {
			return Meeting{}, errNotDue
		}
		now := time.Now()
		s.mu.Lock()
		if s.agenda.due(bot, upcoming, now, lead) {
			targetBot = bot
			s.mu.Unlock()
		} else if callerIsLead {
			keys := make([]string, 0, len(s.agenda.ticks))
			for k := range s.agenda.ticks {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			suffix := "/" + upcoming
			var others []string
			for _, k := range keys {
				other := strings.TrimSuffix(k, suffix)
				if other != k && other != "" && other != bot && s.agenda.due(other, upcoming, now, lead) {
					others = append(others, other)
				}
			}
			s.mu.Unlock()
			targetBot = ""
			for _, other := range others {
				if s.cfg.Entry(ctx, other) {
					targetBot = other
					break
				}
			}
			if targetBot == "" {
				return Meeting{}, errNotDue
			}
		} else {
			s.mu.Unlock()
			return Meeting{}, errNotDue
		}
		if !s.cfg.Entry(ctx, targetBot) {
			return Meeting{}, errNotDue
		}
		if !s.cfg.Eligible(ctx, targetBot) {
			if targetBot != bot {
				s.mu.Lock()
				s.agenda.failures[targetBot+"/"+upcoming] = ErrUnsupported.Error()
				s.mu.Unlock()
				s.changedUpcoming(targetBot)
			}
			return Meeting{}, ErrUnsupported
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	title := ""
	var startAt time.Time
	if upcoming != "" {
		now := time.Now()
		if !s.agenda.due(targetBot, upcoming, now, lead) {
			return Meeting{}, errNotDue
		}
		v := s.agenda.find(upcoming, now)
		if v == nil {
			return Meeting{}, errNotDue
		}
		title, startAt = v.Title, v.Start
		roleID = s.agenda.ticks[targetBot+"/"+upcoming].roleID()
	}
	name, style, sounds, ok := s.resolveRole(roleID)
	if !ok {
		return Meeting{}, ErrInvalid
	}
	busy := func() (Meeting, error) {
		if upcoming != "" && (s.current == nil || s.current.upcoming != upcoming || s.current.view.BotID != targetBot || s.current.ctx.Err() != nil) {
			s.agenda.failures[targetBot+"/"+upcoming] = ErrBusy.Error()
			s.changedUpcoming(targetBot)
		}
		return Meeting{}, ErrBusy
	}
	if s.unavailable() != nil {
		return busy()
	}
	slot, ok := s.cfg.Calls.ReserveMeetingFor(ctx, targetBot)
	if !ok {
		return busy()
	}
	r := s.begin(targetBot, name, style, sounds)
	r.upcoming, r.startAt, r.view.Title = upcoming, startAt, title
	r.startCalled = upcoming == "" && slices.Contains(called, true)
	r.timer = time.AfterFunc(longest, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.leave(r, "time_over", nil)
	})
	s.publish(r)
	go func() {
		defer gosafe.Recover("meeting")
		s.run(r, c, slot)
	}()
	return r.view, nil
}

func (s *Service) leave(r *session, reason string, problem *Problem) {
	if r.ctx.Err() != nil {
		return
	}
	s.tellJudged(r, true)
	before := r.view
	s.closeTalk(r)
	r.view.Listen, r.view.Speak, r.view.AloneUntil, r.view.Reconnecting, r.view.Ready = false, SpeakOff, nil, false, false
	r.hear(false)
	r.voice.set(SpeakOff, time.Now())
	r.view.State = Leaving
	r.view.Error = problem
	r.view.EndReason = reason
	if r.upcoming != "" {
		if err := s.markUpcoming(r, reason == "left_by_user" || reason == "left_by_voice", reason); err != nil {
			slog.Warn("meeting: could not save departure")
		}
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	logGate(r, before, "leave", false)
	r.cancel()
	if r.slides != nil {
		r.slides.dropMark()
	}
	s.publish(r)
}

func (s *Service) Leave() (Meeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.current
	if r == nil {
		return Meeting{}, ErrState
	}
	s.leave(r, "left_by_user", nil)
	return r.view, nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	if s.agenda.expiry != nil {
		s.agenda.expiry.Stop()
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
	s.discard()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.notices != nil {
		s.notices.stop()
	}
	return nil
}
