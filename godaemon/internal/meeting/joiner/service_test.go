package joiner

import (
	"context"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var _ meeting.Joiner = (*Joiner)(nil)

type phone struct {
	mu    sync.Mutex
	heard [][]byte
	n     int
	done  chan error
	caps  chan meeting.Caption
	tick  *time.Ticker
}

func (g *phone) Dial(context.Context, *voicecall.MeetingReservation, string, string) (meeting.Call, error) {
	g.tick = time.NewTicker(20 * time.Millisecond)
	return g, nil
}
func (g *phone) Listen(bool)                      {}
func (g *phone) Redials() <-chan bool             { return nil }
func (g *phone) Captions() <-chan meeting.Caption { return g.caps }
func (g *phone) Steps() []any                     { return nil }
func (g *phone) HangUp(context.Context) error     { return nil }
func (g *phone) Done() <-chan error               { return g.done }
func (g *phone) ReadFrame(ctx context.Context, f *meeting.Frame) error {
	select {
	case <-g.tick.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	for i := 0; i < len(f); i += 2 {
		x := int16(16000 * math.Sin(2*math.Pi*660*float64(g.n)/24000))
		f[i], f[i+1] = byte(x), byte(uint16(x)>>8)
		g.n++
	}
	return nil
}
func (g *phone) WriteFrame(_ context.Context, f *meeting.Frame) error {
	g.mu.Lock()
	g.heard = append(g.heard, append([]byte(nil), f[:]...))
	g.mu.Unlock()
	return nil
}
func (g *phone) take() [][]byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	h := g.heard
	g.heard = nil
	return h
}

func run(t *testing.T, r *room, password string) (*meeting.Service, *phone, *Joiner) {
	j := newJoiner(t)
	g := &phone{done: make(chan error), caps: make(chan meeting.Caption)}
	s, err := meeting.New(context.Background(), meeting.Config{Phone: g, Joiner: j, Calls: &voicecall.Service{}, Dir: filepath.Dir(j.cfg.Dir),
		Entry: func(context.Context, string) bool { return true }, Eligible: func(context.Context, string) bool { return true }, Emit: func(context.Context, string, any) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(context.Background(), "bot", r.link(""), password); err != nil {
		t.Fatal(err)
	}
	return s, g, j
}

func openAll(s *meeting.Service) (meeting.Meeting, error) {
	v := s.Current()
	return s.Gates(meeting.Press{Meeting: v.ID, Gate: v.Gate, Listen: true, Speak: meeting.SpeakFree})
}

func over(s *meeting.Service) bool {
	st := s.Current().State
	return st == meeting.Ended || st == meeting.Failed
}

func TestTheServiceDrivesTheRealJoiner(t *testing.T) {
	r := newRoom(t)
	r.join2(t)
	s, g, j := run(t, r, testPassword)
	waitFor(t, 15*time.Second, "in the meeting", func() bool { return s.Current().State == meeting.InMeeting })
	r.say(440)
	time.Sleep(700 * time.Millisecond)
	g.take()
	time.Sleep(time.Second)
	if h := g.take(); len(h) < 45 || len(h) > 55 || !silent(h) {
		t.Errorf("closed: %d frames, silent %v", len(h), silent(h))
	}
	if _, err := openAll(s); err != nil {
		t.Fatal(err)
	}
	g.caps <- meeting.Caption{Who: "user", Text: "hello"}
	time.Sleep(1500 * time.Millisecond)
	h := g.take()
	t.Logf("open: %d frames, 440 Hz %.2f, 660 Hz at the participant %.2f", len(h), level(h[len(h)-25:], 440), r.heardByOther(660, 300))
	if level(h[len(h)-25:], 440) < 0.2 || r.heardByOther(660, 300) < 0.2 {
		t.Error("no sound")
	}
	r.send("meet", map[string]any{"people": 3})
	t.Log("gates closed after", waitFor(t, 2*time.Second, "gates closed", func() bool { v := s.Current(); return v.Speak == meeting.SpeakOff && !v.Listen }))
	r.send("meet", map[string]any{"people": 2})
	time.Sleep(2500 * time.Millisecond)
	if v := s.Current(); v.State != meeting.InMeeting || v.Listen || v.Speak != meeting.SpeakOff || *v.Participants != 2 {
		t.Errorf("after a short miscount: %+v", v)
	}
	if _, err := openAll(s); err != nil {
		t.Fatal(err)
	}
	r.send("meet", map[string]any{"people": 3})
	t.Log("gates closed after", waitFor(t, 2*time.Second, "gates closed", func() bool { v := s.Current(); return v.Speak == meeting.SpeakOff && !v.Listen }))
	t.Log("ended after", waitFor(t, 15*time.Second, "end", func() bool { return over(s) }))
	v := s.Current()
	t.Logf("%+v", v)
	if v.State != meeting.Ended || v.EndReason != "other_joined" {
		t.Error("wrong end")
	}
	if left, _ := filepath.Glob(filepath.Join(j.cfg.Dir, "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestTheServiceShowsWhyJoiningFailed(t *testing.T) {
	r := newRoom(t)
	r.solo = true
	s, _, _ := run(t, r, "000000")
	waitFor(t, 20*time.Second, "end", func() bool { return over(s) })
	v := s.Current()
	t.Logf("state %s error %+v", v.State, v.Error)
	if v.Error == nil || v.Error.Code != CodeRefused {
		t.Error("the reason of the joiner is lost")
	}
}
