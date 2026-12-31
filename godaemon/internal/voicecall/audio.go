package voicecall

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	SampleRate  = 24000
	FrameBytes  = SampleRate / 50 * 2
	frameTime   = 20 * time.Millisecond
	bufferDepth = 10
	rateBurst   = 1000
	ratePerSec  = 55
)

var ErrAudioMissing = errors.New("voicecall: this host cannot carry call audio")

type Device interface {
	WriteMic(frame []byte) error
	ReadSpeaker(frame []byte) error
	InUse(ctx context.Context) (bool, error)
	Done() <-chan struct{}
	Close()
}

type Audio interface {
	Ready(botID string) bool
	Open(ctx context.Context, owner Owner, pid int) (Device, error)
}

type faulty interface {
	Fault() string
	Stuck() bool
	Input() string
}

func deviceEnd(dev Device) string {
	if f, ok := dev.(faulty); ok && f.Fault() != "" {
		return f.Fault()
	}
	return EndAudioFailed
}

type Owner struct {
	BotID string `json:"bot_id"`
	RunID string `json:"run_id"`
}

type ring struct {
	mu     sync.Mutex
	frames [][]byte
	lines  []bool
	ready  chan struct{}
}

func newRing() *ring { return &ring{ready: make(chan struct{}, 1)} }

func (r *ring) push(frame []byte) { r.put(frame, false) }

func (r *ring) pushLine(frame []byte) { r.put(frame, true) }

func (r *ring) put(frame []byte, line bool) {
	r.mu.Lock()
	if len(r.frames) >= bufferDepth {
		r.frames, r.lines = r.frames[1:], r.lines[1:]
	}
	r.frames, r.lines = append(r.frames, frame), append(r.lines, line)
	r.mu.Unlock()
	select {
	case r.ready <- struct{}{}:
	default:
	}
}

func (r *ring) pop() ([]byte, bool) {
	f, _, ok := r.popTagged()
	return f, ok
}

func (r *ring) popTagged() (frame []byte, line, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.frames) == 0 {
		return nil, false, false
	}
	frame, line = r.frames[0], r.lines[0]
	r.frames, r.lines = r.frames[1:], r.lines[1:]
	return frame, line, true
}

func (r *ring) waiting() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frames)
}

func (r *ring) clear() {
	r.mu.Lock()
	r.frames, r.lines = nil, nil
	r.mu.Unlock()
}

type limiter struct {
	tokens float64
	last   time.Time
}

func (l *limiter) allow(now time.Time) bool {
	if l.last.IsZero() {
		l.tokens = rateBurst
	} else if d := now.Sub(l.last); d > 0 {
		l.tokens = min(rateBurst, l.tokens+d.Seconds()*ratePerSec)
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}
