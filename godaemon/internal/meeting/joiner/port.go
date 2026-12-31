package joiner

import (
	"context"
	"time"
)

const (
	mark      = " (AI)"
	guestName = "Claude" + mark
)

func (j *Joiner) current() *session {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.now
}

func (j *Joiner) Join(ctx context.Context, meetingID, link, password string) error {
	return j.JoinAs(ctx, meetingID, "", link, password)
}

func (j *Joiner) JoinAs(ctx context.Context, meetingID, name, link, password string) error {
	return j.JoinAt(ctx, meetingID, name, link, password, time.Time{})
}

func (j *Joiner) JoinAt(ctx context.Context, meetingID, name, link, password string, startAt time.Time) error {
	s, err := j.openAs(ctx, name, link, password, startAt)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.id, j.now = meetingID, s
	return nil
}

func (j *Joiner) SetGates(ctx context.Context, listen, speak bool, seen uint64) error {
	s := j.current()
	if s == nil {
		return ErrEnded
	}
	return s.SetGates(ctx, listen, speak, seen)
}

func (j *Joiner) Slides(ctx context.Context, meetingID, cmd string, label string) (any, error) {
	if !j.cfg.Slides {
		return nil, ErrEnded
	}
	j.mu.Lock()
	id, s := j.id, j.now
	j.mu.Unlock()
	if s == nil {
		return nil, ErrEnded
	}
	if id != meetingID {
		return nil, failure(CodeMeetingChanged, "")
	}
	return s.Slides(ctx, cmd, label)
}

func (j *Joiner) ShowSlide(ctx context.Context, meetingID string, page int, jpeg []byte, mark ...*SlideMark) (bool, error) {
	if !j.cfg.Slides {
		return false, ErrEnded
	}
	j.mu.Lock()
	id, s := j.id, j.now
	j.mu.Unlock()
	if s == nil {
		return false, ErrEnded
	}
	if id != meetingID {
		return false, failure(CodeMeetingChanged, "")
	}
	return s.ShowSlide(ctx, page, jpeg, mark...)
}

func (j *Joiner) Participants() <-chan State {
	s := j.current()
	if s == nil {
		return nil
	}
	return s.changes
}

func (j *Joiner) Speakers() <-chan SpeakerEvent {
	s := j.current()
	if s == nil {
		return nil
	}
	return s.speakers
}

func (j *Joiner) State() State {
	s := j.current()
	if s == nil {
		return State{Participants: unreadable}
	}
	return s.State()
}

func (j *Joiner) ReadFrame(ctx context.Context, dst *[FrameBytes]byte) error {
	s := j.current()
	if s == nil {
		return ErrEnded
	}
	return s.ReadFrame(ctx, dst)
}

func (j *Joiner) WriteFrame(_ context.Context, src *[FrameBytes]byte) error {
	s := j.current()
	if s == nil {
		return ErrEnded
	}
	return s.WriteFrame(src)
}

func (j *Joiner) Done() <-chan error {
	s := j.current()
	if s == nil {
		return nil
	}
	return s.over
}

func (j *Joiner) Leave(ctx context.Context, meetingID string) error {
	j.mu.Lock()
	s := j.now
	if s != nil && j.id != meetingID {
		j.mu.Unlock()
		return failure(CodeBusy, "")
	}
	j.mu.Unlock()
	if s != nil {
		s.end(CodeLeft)
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := j.cleanup(); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.now == s {
		j.now = nil
	}
	return nil
}
