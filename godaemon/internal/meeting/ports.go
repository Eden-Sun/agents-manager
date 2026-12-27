package meeting

import (
	"context"
	"errors"
	"time"
)

const FrameBytes = 960

type Frame = [FrameBytes]byte

type Caption struct {
	Seq     uint64    `json:"seq"`
	Who     string    `json:"who"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
	Unheard bool      `json:"unheard,omitempty"`
}

var ErrUnfinished = errors.New("meeting: the guest is still being closed")

type Audio interface {
	ReadFrame(ctx context.Context, dst *Frame) error
	WriteFrame(ctx context.Context, src *Frame) error
	Done() <-chan error
}

type Guest interface {
	Briefing(ctx context.Context, botID string) (string, error)
	Start(ctx context.Context, meetingID, botID, briefing string) (Audio, error)
	Captions() <-chan Caption
	Redials() <-chan bool
	Wishes(ctx context.Context) ([]string, error)
	Stop(ctx context.Context, meetingID string) error
}

type PageState = struct {
	Participants  int
	Listen, Speak bool
	AloneUntil    time.Time
}

type Joiner interface {
	Audio
	Join(ctx context.Context, meetingID, link, password string) error
	SetGates(ctx context.Context, listen, speak bool) error
	Participants() <-chan PageState
	State() PageState
	Leave(ctx context.Context, meetingID string) error
}
