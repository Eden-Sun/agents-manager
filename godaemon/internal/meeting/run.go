package meeting

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	captionsKept = time.Hour
	wordsLate    = 5 * time.Second
	heardKept    = 20
)

func (s *Service) run(r *session, c credentials, slot *voicecall.MeetingReservation) {
	var workers sync.WaitGroup
	var call Call
	recorded := false
	told := false
	guarded := func(fn func()) {
		defer func() {
			if recover() != nil || r.ctx.Err() == nil {
				s.fail(r, nil)
			}
		}()
		fn()
	}
	defer func() {
		workers.Wait()
		s.finish(r, call, slot, recorded, told)
	}()
	guarded(func() {
		if s.record(r.ctx, r.view.ID) != nil {
			return
		}
		recorded = true
		began := time.Now()
		var dialled, joined time.Duration
		var inside bool
		var attempts sync.WaitGroup
		attempts.Go(func() {
			defer s.failOnPanic(r)
			if r.upcoming != "" && !s.waitTurn(r) {
				return
			}
			told = true
			s.tellStart(r)
			if r.ctx.Err() != nil {
				return
			}
			got, err := s.cfg.Phone.Dial(r.ctx, slot, r.view.BotID, r.view.Name, r.style)
			if err != nil || got == nil {
				s.fail(r, err)
				return
			}
			call, dialled = got, time.Since(began)
			workers.Go(func() { guarded(func() { s.end(r, got) }) })
			if r.upcoming == "" {
				s.ready(r, got)
			}
		})
		attempts.Go(func() {
			defer s.failOnPanic(r)
			j := s.cfg.Joiner
			var err error
			if aj, ok := j.(interface {
				JoinAt(context.Context, string, string, string, string, time.Time) error
			}); ok {
				err = aj.JoinAt(r.ctx, r.view.ID, r.view.Name, c.link, c.password, r.startAt)
			} else if nj, ok := j.(interface {
				JoinAs(context.Context, string, string, string, string) error
			}); ok {
				err = nj.JoinAs(r.ctx, r.view.ID, r.view.Name, c.link, c.password)
			} else {
				err = j.Join(r.ctx, r.view.ID, c.link, c.password)
			}
			if err != nil {
				s.fail(r, err)
				return
			}
			joined, inside = time.Since(began), true
			changes := j.Participants()
			workers.Go(func() { guarded(func() { s.end(r, j) }) })
			workers.Go(func() { guarded(func() { s.follow(r, changes) }) })
			if src, ok := j.(speakerSource); ok {
				if spk := src.Speakers(); spk != nil {
					workers.Go(func() { guarded(func() { s.followSpeakers(r, spk) }) })
				}
			}
		})
		attempts.Wait()
		if call == nil || !inside || r.ctx.Err() != nil {
			return
		}
		s.attachSpeakerSink(r, call)
		if r.upcoming != "" {
			if err := s.openApproved(r, call); err != nil {
				s.fail(r, err)
				return
			}
		} else if r.startCalled {
			s.openInitialCalled(r)
		}
		slog.Info("meeting: joined", append([]any{"meeting", r.view.ID, "seen_ms", joined.Milliseconds(), "answering_ms", max(dialled, joined).Milliseconds(), "call_ms", dialled.Milliseconds()}, slices.Concat(call.Steps(), s.cfg.Joiner.Steps())...)...)
		stream := func(fn func()) {
			workers.Go(func() {
				guarded(func() {
					fn()
					if r.ctx.Err() == nil {
						select {
						case <-r.ctx.Done():
						case <-time.After(100 * time.Millisecond):
						}
					}
				})
			})
		}
		j := s.cfg.Joiner
		stream(func() { s.pipe(r, j, call) })
		stream(func() { s.speak(r, call, j) })
		if s.notices != nil {
			stream(func() { s.hushForNotices(r) })
		}
		stream(func() { s.listen(r, call, c) })
		if _, ok := call.(cuer); ok {
			stream(func() { s.watchShare(r) })
		}
		s.redials(r, call)
	})
}

func (s *Service) failOnPanic(r *session) {
	if recover() != nil {
		s.fail(r, nil)
	}
}

func (s *Service) ready(r *session, call Call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() == nil {
		r.view.Ready, r.call = true, call
		call.Listen(r.view.Listen)
		s.publish(r)
	}
}

func (s *Service) end(r *session, a Audio) {
	select {
	case <-r.ctx.Done():
	case err := <-a.Done():
		s.fail(r, err)
	}
}

func (s *Service) follow(r *session, changes <-chan PageState) {
	for s.syncPage(r) {
		select {
		case <-r.ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				changes = nil
			}
		}
	}
}

func (s *Service) attachSpeakerSink(r *session, call Call) {
	sink, ok := call.(speakerSink)
	if !ok {
		return
	}
	r.spkMu.Lock()
	defer r.spkMu.Unlock()
	for _, ev := range r.pendingSpk {
		forwardSpeaker(sink, ev)
	}
	r.pendingSpk = nil
	r.spkSink = sink
}

func forwardSpeaker(sink speakerSink, ev SpeakerEvent) {
	if sink == nil {
		return
	}
	switch ev.Kind {
	case "start":
		sink.SpeakerStart(ev.Name, ev.At)
	case "stop":
		sink.SpeakerStop(ev.Name, ev.At)
	case "reset":
		sink.SpeakerReset(ev.At)
	}
}

func isSelfSpeaker(got, botName string) bool {
	g := strings.TrimSpace(got)
	if g == "" {
		return false
	}
	for _, self := range []string{botName, botName + " (AI)", "Claude (AI)"} {
		if self != "" && strings.EqualFold(g, strings.TrimSpace(self)) {
			return true
		}
	}
	return false
}

func (s *Service) followSpeakers(r *session, events <-chan SpeakerEvent) {
	for {
		select {
		case <-r.ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			s.handleSpeaker(r, ev)
		}
	}
}

func (s *Service) handleSpeaker(r *session, ev SpeakerEvent) {
	s.mu.Lock()
	if r.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	if ev.Kind == "unavailable" {
		if !r.spkNoTiles {
			r.spkNoTiles = true
			slog.Info("meeting: speaker labels unavailable", "meeting", r.view.ID)
		}
		s.mu.Unlock()
		return
	}
	if (ev.Kind == "start" || ev.Kind == "stop") && isSelfSpeaker(ev.Name, r.view.Name) {
		s.mu.Unlock()
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	switch ev.Kind {
	case "start":
		r.speakers.Start(ev.Name, ev.At)
	case "stop":
		r.speakers.Stop(ev.Name, ev.At)
	case "reset":
		r.speakers.Reset(ev.At)
	default:
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	r.spkMu.Lock()
	defer r.spkMu.Unlock()
	if r.spkSink != nil {
		forwardSpeaker(r.spkSink, ev)
	} else if len(r.pendingSpk) < 128 {
		r.pendingSpk = append(r.pendingSpk, ev)
	}
}

func (s *Service) syncPage(r *session) bool {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	if r.ctx.Err() != nil {
		return false
	}
	s.applyPage(r, s.cfg.Joiner.State(), nil)
	return r.ctx.Err() == nil
}

func (s *Service) applyPage(r *session, p PageState, want *Press) Meeting {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return r.view
	}
	v, before := &r.view, r.view
	listen, mode := v.Listen, v.Speak
	source, closings := "page", p.Closings != r.closings
	if want != nil {
		source = "press"
		listen, mode = want.Listen, want.Speak
	}
	closed := listen && !p.Listen || mode != SpeakOff && !p.Speak || p.Closings != r.closings
	if !p.Speak {
		mode = SpeakOff
	}
	less := v.Listen && !p.Listen || slices.Index(speakModes, mode) < slices.Index(speakModes, v.Speak)
	if closed || less {
		v.Gate++
	}
	r.closings = p.Closings
	if v.Listen != p.Listen {
		r.epoch++
		r.hear(p.Listen)
	}
	v.Listen, v.Speak = p.Listen, mode
	if before.Listen && !v.Listen || before.Speak != v.Speak || closings {
		s.closeTalk(r)
	}
	r.voice.set(mode, time.Now())
	logGate(r, before, source, closings)
	if p.Participants < 0 {
		v.Participants = nil
	} else {
		v.Participants = &p.Participants
	}
	v.AloneUntil = nil
	if !p.AloneUntil.IsZero() {
		v.AloneUntil = &p.AloneUntil
	}
	v.Met = v.Met || p.Met || p.Participants >= 2
	if v.JoinedAt == nil {
		now := time.Now().UTC()
		v.JoinedAt = &now
	}
	v.State = InMeeting
	if want != nil || !reflect.DeepEqual(before, *v) {
		s.publish(r)
	}
	return *v
}

var speakModes = []string{SpeakOff, SpeakCalled, SpeakFree}

type Press struct {
	Meeting string
	Gate    uint64
	Listen  bool
	Speak   string
}

func (p Press) closes() bool { return !p.Listen && p.Speak == SpeakOff }

func (p Press) onlyClosing(v Meeting) Press {
	p.Listen = p.Listen && v.Listen
	if p.Speak == SpeakFree || v.Speak == SpeakOff {
		p.Speak = v.Speak
	}
	return p
}

func (s *Service) Gates(asked Press) (Meeting, error) {
	if asked.Speak != SpeakOff && asked.Speak != SpeakCalled && asked.Speak != SpeakFree {
		return Meeting{}, ErrInvalid
	}
	s.mu.Lock()
	r := s.current
	if r == nil || r.ctx.Err() != nil {
		s.mu.Unlock()
		return Meeting{}, ErrState
	}
	v := r.view
	s.mu.Unlock()
	if v.State != InMeeting || !v.Ready {
		if asked.closes() {
			return v, nil
		}
		return Meeting{}, ErrState
	}
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	j := s.cfg.Joiner
	seen := j.State()
	v = s.applyPage(r, seen, nil)
	gate := v.Gate
	press := asked
	if asked.Meeting != v.ID || asked.Gate != v.Gate {
		press = asked.onlyClosing(v)
	}
	if r.ctx.Err() != nil {
		return Meeting{}, ErrState
	}
	s.mu.Lock()
	r.pressed = true
	if press.Speak == SpeakOff {
		r.voice.set(SpeakOff, time.Now())
	}
	if !press.Listen {
		r.hear(false)
	}
	s.mu.Unlock()
	ok := bounded(r.ctx, time.Second, func(ctx context.Context) error {
		return j.SetGates(ctx, press.Listen, press.Speak != SpeakOff, seen.Closings)
	})
	v = s.applyPage(r, j.State(), &press)
	if !press.closes() && r.ctx.Err() == nil && v.Gate != gate && (v.Listen != press.Listen || v.Speak != press.Speak) {
		return v, ErrChanged
	}
	if !ok || r.ctx.Err() != nil || v.Listen != press.Listen || v.Speak != press.Speak {
		return Meeting{}, ErrState
	}
	if press != asked {
		return v, ErrChanged
	}
	return v, nil
}

type heard struct{ from, to time.Time }

func (r *session) hear(on bool) {
	if r.call != nil {
		r.call.Listen(on)
	}
	now, n := time.Now(), len(r.heard)
	open := n > 0 && r.heard[n-1].to.IsZero()
	switch {
	case on && !open && !r.view.Reconnecting:
		r.heard = append(r.heard[max(0, n-heardKept):], heard{from: now})
	case !on && open:
		r.heard[n-1].to = now.Add(wordsLate)
	}
}

func (r *session) cut() {
	now := time.Now()
	for i := range r.heard {
		if to := r.heard[i].to; to.IsZero() || to.After(now) {
			r.heard[i].to = now
		}
	}
}

func (r *session) hears(at time.Time) bool {
	return slices.ContainsFunc(r.heard, func(h heard) bool {
		return !at.Before(h.from) && (h.to.IsZero() || at.Before(h.to))
	})
}

func (s *Service) pipe(r *session, from, to Audio) {
	for r.ctx.Err() == nil {
		s.mu.Lock()
		epoch := r.epoch
		s.mu.Unlock()
		var frame Frame
		if from.ReadFrame(r.ctx, &frame) != nil {
			return
		}
		s.mu.Lock()
		if !r.view.Listen || epoch != r.epoch {
			clear(frame[:])
		}
		if from == Audio(s.cfg.Joiner) {
			r.hearPeople(&frame)
		}
		s.mu.Unlock()
		if r.ctx.Err() != nil || to.WriteFrame(r.ctx, &frame) != nil {
			return
		}
	}
}

func (s *Service) speak(r *session, from, to Audio) {
	for r.ctx.Err() == nil {
		var frame Frame
		if from.ReadFrame(r.ctx, &frame) != nil {
			return
		}
		s.mu.Lock()
		if r.ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		frame = r.voice.next(&frame, time.Now())
		if r.outGain != nil {
			r.outGain.process(frame[:])
		}
		s.tellJudged(r, false)
		s.tellMarks(r)
		s.syncRepeat(r)
		s.syncCue(r)
		s.syncFollow(r)
		s.mu.Unlock()
		if to.WriteFrame(r.ctx, &frame) != nil {
			return
		}
	}
}

func (s *Service) redials(r *session, call Call) {
	redials := call.Redials()
	for {
		select {
		case <-r.ctx.Done():
			return
		case on, ok := <-redials:
			if !ok {
				redials = nil
				continue
			}
			s.mu.Lock()
			if r.ctx.Err() == nil {
				before := r.view
				s.closeTalk(r)
				r.cue = shareCue{}
				r.voice.restart(time.Now())
				if r.outGain != nil {
					r.outGain.reset()
				}
				r.cut()
				logGate(r, before, "redial", false)
				changed := before.Presentation != "" || before.FollowUpUntil != nil || before.RepeatSeq != 0
				if r.view.Reconnecting != on || changed {
					r.view.Reconnecting = on
					s.publish(r)
				}
				r.hear(r.view.Listen)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Service) listen(r *session, call Call, c credentials) {
	captions := call.Captions()
	for {
		select {
		case <-r.ctx.Done():
			return
		case cap, ok := <-captions:
			if !ok {
				return
			}
			if (cap.Who != "user" && cap.Who != "claude") || cap.Text == "" || len(cap.Text) > 16384 {
				continue
			}
			s.caption(r, c, cap)
		}
	}
}

func (s *Service) caption(r *session, c credentials, cap Caption) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	said := cap.Text
	cap.Text = c.hide(said)
	now := time.Now()
	if cap.At.IsZero() {
		cap.At = now.UTC()
	}
	if cap.Who == "claude" && r.voice.fresh {
		return
	}
	if cap.Who == "claude" {
		r.voice.claude(cap, now)
		s.tellJudged(r, false)
		time.AfterFunc(matchWait, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if r.ctx.Err() == nil {
				s.tellJudged(r, false)
			}
		})
		return
	}
	heard := r.hears(cap.At)
	var known []string
	if r.speakers != nil {
		known = r.speakers.Names()
	}
	if r.voice.name.inFor(said, known) && !(cap.Echo && !calledBesideIntro(r.voice.name, r.view.Name, said)) {
		slog.Info("meeting: name_match", "meeting", r.view.ID, "caption_delay_ms", max(0, now.Sub(cap.At).Milliseconds()), "speak_mode", r.voice.mode,
			"voice_state", r.voice.state.String(), "follow_up_open", r.voice.followOpen(now), "discarded", r.voice.mode == SpeakOff || !heard)
	}
	if !heard {
		return
	}
	if cap.Echo && !calledBesideIntro(r.voice.name, r.view.Name, said) {
		r.voice.echo()
	} else {
		if r.speakers != nil {
			cap.Speaker = r.speakers.AttributeAt(cap.At, r.lastUserAt)
		}
		if r.voice.user(said, cap.Speaker, known, now) {
			if s.endRepeat(r, "cleared") {
				s.publish(r)
			}
		}
		s.syncFollow(r)
		r.lastUserAt = cap.At
	}
	s.tell(r, cap)
	if spokenLeave(said, r.names) {
		s.leave(r, "left_by_voice", nil)
	}
}

func (s *Service) tellJudged(r *session, all bool) {
	for _, c := range r.voice.judged(time.Now(), all) {
		s.tell(r, c.Caption)
		if c.answer != nil {
			r.marks = append(r.marks, marked{s.seq, c.answer})
			s.deliver(r, r.captions[len(r.captions)-1])
		}
	}
}

func (s *Service) tell(r *session, cap Caption) {
	s.seq++
	cap.Seq = s.seq
	r.captions = append(r.captions, cap)
	_ = s.cfg.Emit(r.ctx, "meeting_caption", cap)
}

func (s *Service) finish(r *session, call Call, slot *voicecall.MeetingReservation, recorded, told bool) {
	ctx := context.Background()
	id := r.view.ID
	unclean := false
	if recorded {
		r.gateMu.Lock()
		bounded(ctx, time.Second, func(ctx context.Context) error { return s.cfg.Joiner.SetGates(ctx, false, false, 0) })
		r.gateMu.Unlock()
		s.mu.Lock()
		r.voice.finish()
		s.tellMarks(r)
		s.mu.Unlock()
		var both sync.WaitGroup
		if call != nil {
			both.Go(func() {
				if !bounded(ctx, 15*time.Second, call.HangUp) {
					slog.Warn("meeting: the call did not end in time; the call engine goes on closing it", "meeting", id)
				}
			})
		}
		both.Go(func() {
			s.cfg.Joiner.Discard()
			unclean = s.closePage(ctx, id) != nil
		})
		both.Wait()
	}
	slot.Release()
	s.mu.Lock()
	joined := r.view.JoinedAt != nil
	s.mu.Unlock()
	if joined {
		s.meetingOver(ctx, r.view.BotID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(r.done)
	if r.speakers != nil {
		r.speakers.CloseAll(time.Now().UTC())
	}
	if unclean {
		s.retryCleanup(id, time.Second)
		if r.view.Error == nil {
			r.view.Error = &Problem{"cleanup_failed", messages["cleanup_failed"]}
		}
	}
	r.view.State = Ended
	if r.view.Error != nil {
		r.view.State = Failed
	}
	s.publish(r)
	if told && s.notices != nil {
		s.notices.end(id, r.view.BotID)
	}
	time.AfterFunc(captionsKept, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.captions = nil
	})
}
