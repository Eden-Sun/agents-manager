package meeting

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const FrameBytes = 960

type Frame = [FrameBytes]byte

type Caption struct {
	Seq            uint64    `json:"seq"`
	Who            string    `json:"who"`
	Text           string    `json:"text"`
	At             time.Time `json:"at"`
	Unheard        bool      `json:"unheard,omitempty"`
	Speaker        string    `json:"speaker,omitempty"`
	Delivery       string    `json:"delivery,omitempty"`
	DeliveryReason string    `json:"delivery_reason,omitempty"`
	Echo           bool      `json:"-"`
}

type SpeakerEvent = struct {
	Kind string
	Name string
	At   time.Time
}

type speakerSource interface {
	Speakers() <-chan SpeakerEvent
}

type repeater interface {
	Repeat() (<-chan struct{}, bool)
}

type cuer interface {
	LoadShare()
	ShareCue(sharing bool) (done <-chan voicecall.CueEnd, ready bool)
}

type deliverySink interface {
	Delivered(seq uint64, text string, at time.Time, delivery, reason string)
}

type speakerSink interface {
	SpeakerStart(name string, at time.Time)
	SpeakerStop(name string, at time.Time)
	SpeakerReset(at time.Time)
}

type Audio interface {
	ReadFrame(ctx context.Context, dst *Frame) error
	WriteFrame(ctx context.Context, src *Frame) error
	Done() <-chan error
}

type Phone interface {
	Dial(ctx context.Context, slot *voicecall.MeetingReservation, botID, name, style string) (Call, error)
}

type Call interface {
	Audio
	Listen(on bool)
	Captions() <-chan Caption
	Redials() <-chan bool
	Steps() []any
	HangUp(ctx context.Context) error
}

type PageState = struct {
	Participants  int
	Met           bool
	Listen, Speak bool
	AloneUntil    time.Time
	Closings      uint64
}

type Joiner interface {
	Audio
	Prepare(ctx context.Context) error
	Discard()
	Join(ctx context.Context, meetingID, link, password string) error
	Steps() []any
	SetGates(ctx context.Context, listen, speak bool, seen uint64) error
	Slides(ctx context.Context, meetingID, cmd string, label string) (any, error)
	ShowSlide(ctx context.Context, meetingID string, page int, jpeg []byte, mark ...*SlideMark) (bool, error)
	Participants() <-chan PageState
	State() PageState
	Leave(ctx context.Context, meetingID string) error
}
