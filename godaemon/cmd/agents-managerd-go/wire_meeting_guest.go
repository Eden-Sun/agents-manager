package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type guestHost struct{ *macHosts }

var _ meetingguest.Host = guestHost{}

func (c *core) newGuests(dataDir string, macs *macHosts) *meetingguest.Service {
	return &meetingguest.Service{Dir: voicecall.Dir(dataDir), Host: guestHost{macs}, NewID: db.NewULID, Timing: meetingguest.DefaultTiming()}
}

func (h guestHost) OpenPane(ctx context.Context, host, label string) (string, string, error) {
	return h.openHidden(ctx, host, label)
}

func (h guestHost) ClosePane(ctx context.Context, host, workspace, label string) error {
	return h.closeHidden(ctx, host, workspace, label)
}

func (h guestHost) SweepPanes(ctx context.Context, host, label string) error {
	return h.sweepHidden(ctx, host, label)
}

func (h guestHost) Screen(ctx context.Context, host, pane string, styled bool) (string, error) {
	fence, session, err := h.session(ctx, host)
	if err != nil {
		return "", err
	}
	read := h.c.rt.HerdrPort.PaneRead
	if styled {
		read = h.c.rt.HerdrPort.PaneReadANSI
	}
	out, err := read(ctx, fence, session, pane, ports.PaneReadVisible, voiceCallScreenLines)
	if err == nil && out.PaneID != "" && out.PaneID != pane {
		err = voicecall.ErrOtherRun
	}
	return out.Text, err
}

func (h guestHost) SendText(ctx context.Context, host, pane, text string) error {
	fence, session, err := h.session(ctx, host)
	if err != nil {
		return err
	}
	return h.c.rt.HerdrPort.PaneSendText(ctx, fence, session, pane, text)
}

func (h guestHost) SendKeys(ctx context.Context, host, pane string, keys []string) error {
	fence, session, err := h.session(ctx, host)
	if err != nil {
		return err
	}
	return h.c.rt.HerdrPort.PaneSendKeys(ctx, fence, session, pane, keys)
}

func (h guestHost) Claude(ctx context.Context, host, pane string) (int, error) {
	fence, session, err := h.session(ctx, host)
	if err != nil {
		return 0, err
	}
	info, err := h.c.rt.HerdrPort.PaneGet(ctx, fence, session, pane)
	if err != nil || info == nil {
		return 0, err
	}
	procs, err := h.c.rt.HerdrPort.PaneProcessInfo(ctx, fence, session, pane)
	if err != nil {
		return 0, err
	}
	return claudePID(procs), nil
}

func claudePID(procs []ports.HerdrProcessInfo) int {
	for _, p := range procs {
		if p.PID != nil && strings.HasPrefix(filepath.Base(strings.Fields(p.Command() + " -")[0]), "claude") {
			return int(*p.PID)
		}
	}
	return 0
}

func (m *macHosts) guestPane(owner voicecall.Owner) (pane, socket string, err error) {
	g := m.c.guests.Get(owner.BotID)
	if g == nil || g.RunID() != owner.RunID {
		return "", "", voicecall.ErrOtherRun
	}
	socket, ok := m.c.hosts.conns.mgr.RemoteSocket(g.HostName())
	if !ok {
		return "", "", errors.New("the guest's Herdr session on the Mac is not known")
	}
	return g.Pane(), socket, nil
}

func (c *core) guestHostOf(id string) (string, error) {
	if g := c.guests.Get(id); g != nil {
		return g.HostName(), nil
	}
	return "", errCallBotGone
}

type guestBots struct {
	voicecall.Bots
	guests *meetingguest.Service
}

var _ voicecall.Bots = guestBots{}

func (b guestBots) IsMeetingGuest(id string) bool { return b.guests.Get(id) != nil }

func (b guestBots) of(id string) voicecall.Bots {
	if !meetingguest.IsGuest(id) {
		return b.Bots
	}
	if g := b.guests.Get(id); g != nil {
		return g
	}
	return goneGuest{}
}

func (b guestBots) Bot(ctx context.Context, id string) (voicecall.Bot, error) {
	return b.of(id).Bot(ctx, id)
}

func (b guestBots) Lock(ctx context.Context, id string) (func(), error) {
	return b.of(id).Lock(ctx, id)
}

func (b guestBots) Process(ctx context.Context, id, runID string) (voicecall.Process, error) {
	return b.of(id).Process(ctx, id, runID)
}

func (b guestBots) Composer(ctx context.Context, id, runID string) (string, error) {
	return b.of(id).Composer(ctx, id, runID)
}

func (b guestBots) Screen(ctx context.Context, id, runID string) (string, error) {
	return b.of(id).Screen(ctx, id, runID)
}

func (b guestBots) SendText(ctx context.Context, id, runID, text string) error {
	return b.of(id).SendText(ctx, id, runID, text)
}

func (b guestBots) SendKeys(ctx context.Context, id, runID string, keys ...string) error {
	return b.of(id).SendKeys(ctx, id, runID, keys...)
}

type goneGuest struct{}

func (goneGuest) Bot(context.Context, string) (voicecall.Bot, error) { return voicecall.Bot{}, nil }

func (goneGuest) Lock(context.Context, string) (func(), error) { return nil, voicecall.ErrOtherRun }

func (goneGuest) Process(context.Context, string, string) (voicecall.Process, error) {
	return voicecall.Process{}, voicecall.ErrOtherRun
}

func (goneGuest) Composer(context.Context, string, string) (string, error) {
	return "", voicecall.ErrOtherRun
}

func (goneGuest) Screen(context.Context, string, string) (string, error) {
	return "", voicecall.ErrOtherRun
}

func (goneGuest) SendText(context.Context, string, string, string) error {
	return voicecall.ErrOtherRun
}

func (goneGuest) SendKeys(context.Context, string, string, ...string) error {
	return voicecall.ErrOtherRun
}

type guestTalk struct{ voicecall.Talk }

func (t guestTalk) Started(ctx context.Context, botID, runID, callID string, at time.Time) {
	if !meetingguest.IsGuest(botID) {
		t.Talk.Started(ctx, botID, runID, callID, at)
	}
}
