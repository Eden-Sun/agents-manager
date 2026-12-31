package meeting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const captionRoom = 64

type EnginePhone struct {
	Intro func(name, style string) [][]byte
	Again func() [][]byte
	Share func(sharing bool) [][]byte
}

var _ Phone = EnginePhone{}

type coded struct{ code string }

func (e coded) Error() string             { return "meeting: " + e.code }
func (e coded) Problem() (string, string) { return e.code, "" }

type engineCall struct {
	call     *voicecall.Call
	link     *voicecall.Link
	captions chan Caption
	redials  chan bool
	done     chan error
	again    func() [][]byte
	load     func(sharing bool) [][]byte
	shareMu  sync.Mutex
	share    [2][][]byte
}

func introCache(load func(name, style string) [][]byte, name, style string) func() [][]byte {
	var mu sync.Mutex
	cached := load(name, style)
	return func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		if len(cached) == 0 {
			cached = load(name, style)
		}
		return cached
	}
}

func (p EnginePhone) Dial(ctx context.Context, slot *voicecall.MeetingReservation, botID, name, style string) (Call, error) {
	var spoken func() [][]byte
	if p.Intro != nil {
		spoken = introCache(p.Intro, name, style)
	}
	call, link, no := slot.Start(ctx, botID, voicecall.MeetingCall{Name: name, Style: style, Intro: spoken})
	if no != nil {
		return nil, coded{no.Reason}
	}
	c := &engineCall{call: call, link: link, captions: make(chan Caption, captionRoom), redials: make(chan bool, 1), done: make(chan error, 1), again: p.Again}
	c.load = p.Share
	c.LoadShare()
	ready := make(chan struct{})
	go c.watch(ready)
	select {
	case <-ready:
		return c, nil
	case <-link.Closed:
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, coded{link.Final().Reason}
}

func (c *engineCall) watch(ready chan struct{}) {
	defer gosafe.Recover("meeting call")
	for {
		select {
		case e := <-c.link.Events:
			switch v := e.(type) {
			case voicecall.Said:
				if v.Intro {
					continue
				}
				select {
				case c.captions <- Caption{Who: v.Who, Text: v.Text, At: v.At.UTC(), Echo: v.Echo}:
				default:
					slog.Warn("meeting: a caption was lost")
				}
			case voicecall.Notice:
				switch v.Code {
				case voicecall.NoticeReady:
					close(ready)
				case voicecall.NoticeRedial, voicecall.NoticeRedialed:
					select {
					case <-c.redials:
					default:
					}
					c.redials <- v.Code == voicecall.NoticeRedial
				}
			}
		case <-c.link.Closed:
			c.done <- coded{c.link.Final().Reason}
			close(c.done)
			return
		}
	}
}

func (c *engineCall) ReadFrame(ctx context.Context, dst *Frame) error {
	for {
		if frame, ok := c.call.Speaker(); ok {
			if copy(dst[:], frame) != len(dst) {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		select {
		case <-c.call.SpeakerReady():
		case <-c.link.Closed:
			return io.EOF
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *engineCall) WriteFrame(ctx context.Context, src *Frame) error {
	select {
	case <-c.link.Closed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if frame := *src; !c.call.Mic(c.link, frame[:], time.Now()) {
		return errors.New("meeting: too much audio")
	}
	return nil
}

func (c *engineCall) Repeat() (<-chan struct{}, bool) {
	if c.again == nil {
		return nil, false
	}
	return c.call.Repeat(c.again())
}
func (c *engineCall) LoadShare() {
	if c.load == nil {
		return
	}
	for i := range 2 {
		c.shareMu.Lock()
		missing := len(c.share[i]) == 0
		c.shareMu.Unlock()
		if !missing {
			continue
		}
		frames := c.load(i == 1)
		c.shareMu.Lock()
		c.share[i] = frames
		c.shareMu.Unlock()
	}
}
func (c *engineCall) ShareCue(sharing bool) (<-chan voicecall.CueEnd, bool) {
	c.shareMu.Lock()
	sentence, frames := introline.Stopped, c.share[0]
	if sharing {
		sentence, frames = introline.Sharing, c.share[1]
	}
	c.shareMu.Unlock()
	if len(frames) == 0 {
		return nil, false
	}
	done, _ := c.call.Cue(sentence, frames)
	return done, true
}
func (c *engineCall) Listen(on bool)                         { c.call.Listen(on) }
func (c *engineCall) Captions() <-chan Caption               { return c.captions }
func (c *engineCall) Redials() <-chan bool                   { return c.redials }
func (c *engineCall) Done() <-chan error                     { return c.done }
func (c *engineCall) Steps() []any                           { return c.call.Steps() }
func (c *engineCall) SpeakerStart(name string, at time.Time) { c.call.SpeakerStart(name, at) }
func (c *engineCall) SpeakerStop(name string, at time.Time)  { c.call.SpeakerStop(name, at) }
func (c *engineCall) SpeakerReset(at time.Time)              { c.call.SpeakerReset(at) }
func (c *engineCall) Delivered(seq uint64, text string, at time.Time, delivery, reason string) {
	c.call.Delivered(seq, text, at, delivery, reason)
}

func (c *engineCall) HangUp(ctx context.Context) error {
	c.call.End(voicecall.EndHangup, "")
	select {
	case <-c.link.Closed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the meeting's call did not end: %w", ctx.Err())
	}
}
