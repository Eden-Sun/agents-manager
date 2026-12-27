package meetingguest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	stopWait    = 12 * time.Second
	captionRoom = 64
)

type Port struct {
	Guests *Service
	Engine *voicecall.Service
	Source func(ctx context.Context, botID string) (Source, error)
	Name   func() (name string, sounds []string)

	mu       sync.Mutex
	now      *attendance
	patience time.Duration
}

var _ meeting.Guest = (*Port)(nil)

type attendance struct {
	meeting  string
	guest    *Guest
	call     *voicecall.Call
	link     *voicecall.Link
	captions chan meeting.Caption
	redials  chan bool
	quiet    context.CancelFunc
	silent   chan struct{}
	done     chan error
	closing  sync.Once
	closed   chan struct{}
}

func (p *Port) Briefing(ctx context.Context, botID string) (string, error) {
	from, err := p.Source(ctx, botID)
	if err != nil {
		return "", err
	}
	return p.Guests.Briefing(ctx, from)
}

func (p *Port) Start(ctx context.Context, meetingID, botID, briefing string) (meeting.Audio, error) {
	from, err := p.Source(ctx, botID)
	if err != nil {
		return nil, err
	}
	name, _ := p.Name()
	g, err := p.Guests.Start(ctx, Params{Host: from.Host, ConfigDir: from.ConfigDir, Name: name, Briefing: briefing})
	if err != nil {
		return nil, err
	}
	call, link, no := p.Engine.Start(ctx, g.ID())
	if no != nil {
		g.Close()
		return nil, fail(no.Reason, nil)
	}
	a := &attendance{meeting: meetingID, guest: g, call: call, link: link, captions: make(chan meeting.Caption, captionRoom), redials: make(chan bool, 1), silent: make(chan struct{}), done: make(chan error, 1), closed: make(chan struct{})}
	context.AfterFunc(ctx, func() { call.End(voicecall.EndHangup, "") })
	reading, quiet := context.WithCancel(context.WithoutCancel(ctx))
	a.quiet = quiet
	p.mu.Lock()
	p.now = a
	p.mu.Unlock()
	go a.follow(reading)
	up := make(chan struct{})
	go a.watch(up)
	select {
	case <-up:
		return a, nil
	case <-link.Closed:
		err = fail(link.Final().Reason, nil)
	case <-ctx.Done():
		err = ctx.Err()
	}
	<-p.close(a)
	return nil, err
}

func (a *attendance) follow(ctx context.Context) {
	defer gosafe.Recover("meeting guest captions")
	defer close(a.silent)
	defer close(a.captions)
	a.guest.Captions(ctx, func(c Caption) {
		at, err := time.Parse(time.RFC3339Nano, c.At)
		if err != nil {
			at = time.Now().UTC()
		}
		select {
		case a.captions <- meeting.Caption{Who: c.Who, Text: c.Text, At: at}:
		case <-ctx.Done():
		}
	})
}

func (a *attendance) watch(up chan struct{}) {
	defer gosafe.Recover("meeting guest call")
	ready := sync.OnceFunc(func() { close(up) })
	for {
		select {
		case e := <-a.link.Events:
			if v, ok := e.(voicecall.View); ok && v.State != voicecall.StateConnecting && v.State != voicecall.StateUnknown {
				ready()
			}
			if n, ok := e.(voicecall.Notice); ok && (n.Code == voicecall.NoticeRedial || n.Code == voicecall.NoticeRedialed) {
				select {
				case <-a.redials:
				default:
				}
				a.redials <- n.Code == voicecall.NoticeRedial
			}
		case <-a.link.Closed:
			a.done <- fail(a.link.Final().Reason, nil)
			close(a.done)
			return
		}
	}
}

func (a *attendance) ReadFrame(ctx context.Context, dst *meeting.Frame) error {
	for {
		if frame, ok := a.call.Speaker(); ok {
			if copy(dst[:], frame) != len(dst) {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		select {
		case <-a.call.SpeakerReady():
		case <-a.link.Closed:
			return io.EOF
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (a *attendance) WriteFrame(ctx context.Context, src *meeting.Frame) error {
	select {
	case <-a.link.Closed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if frame := *src; !a.call.Mic(a.link, frame[:], time.Now()) {
		return errors.New("meetingguest: the meeting sends too much audio")
	}
	return nil
}

func (a *attendance) Done() <-chan error { return a.done }

func (p *Port) attending(meetingID string) *attendance {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.now != nil && (meetingID == "" || p.now.meeting == meetingID) {
		return p.now
	}
	return nil
}

func (p *Port) Captions() <-chan meeting.Caption {
	if a := p.attending(""); a != nil {
		return a.captions
	}
	none := make(chan meeting.Caption)
	close(none)
	return none
}

func (p *Port) Redials() <-chan bool {
	if a := p.attending(""); a != nil {
		return a.redials
	}
	return nil
}

func (a *attendance) hangUp(ctx context.Context) error {
	a.call.End(voicecall.EndHangup, "")
	select {
	case <-a.link.Closed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the guest's call did not end: %w", ctx.Err())
	}
}

func (p *Port) Wishes(ctx context.Context) ([]string, error) {
	a := p.attending("")
	if a == nil {
		return nil, fail(CodeGone, nil)
	}
	if err := a.hangUp(ctx); err != nil {
		return nil, fail(CodeWishes, err)
	}
	return a.guest.Wishes(ctx)
}

func (p *Port) end(a *attendance) {
	ctx, cancel := context.WithTimeout(context.Background(), p.Guests.Timing.Cleanup)
	defer cancel()
	if err := a.hangUp(ctx); err != nil {
		slog.Warn("meeting guest: the call did not end in time; its session is closed", "error", err)
	}
	a.quiet()
	if !a.guest.Close() {
		slog.Warn("meeting guest: the rest is removed in the background", "host", a.guest.HostName())
	}
	<-a.silent
	p.mu.Lock()
	if p.now == a {
		p.now = nil
	}
	p.mu.Unlock()
}

func (p *Port) close(a *attendance) <-chan struct{} {
	a.closing.Do(func() {
		go func() {
			defer gosafe.Recover("meeting guest stop")
			defer close(a.closed)
			p.end(a)
		}()
	})
	return a.closed
}

func (p *Port) Stop(ctx context.Context, meetingID string) error {
	a := p.attending(meetingID)
	if a == nil {
		return nil
	}
	wait := stopWait
	if p.patience > 0 {
		wait = p.patience
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-p.close(a):
		return nil
	case <-ctx.Done():
	case <-t.C:
	}
	return meeting.ErrUnfinished
}
