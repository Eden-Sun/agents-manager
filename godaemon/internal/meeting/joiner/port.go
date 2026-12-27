package joiner

import (
	"context"
)

const guestName = "Claude (AI)"

func (j *Joiner) current() *session {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.now
}

func (j *Joiner) Join(ctx context.Context, meetingID, link, password string) error {
	s, err := j.open(ctx, link, password)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.id, j.now = meetingID, s
	return nil
}

func (j *Joiner) SetGates(ctx context.Context, listen, speak bool) error {
	s := j.current()
	if s == nil {
		return ErrEnded
	}
	return s.SetGates(ctx, listen, speak)
}

func (j *Joiner) Participants(context.Context) (int, error) {
	s := j.current()
	if s == nil {
		return 0, ErrEnded
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.reason != "":
		return 0, failure(s.reason, "")
	case s.people < 0:
		return 0, failure(CodeCountUnread, "")
	case s.people == 2 && (!s.linked || s.forced):
		return 0, failure(CodeConnectionLost, "")
	}
	return s.people, nil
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
