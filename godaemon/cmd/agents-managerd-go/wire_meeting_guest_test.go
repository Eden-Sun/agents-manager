package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type namedBots struct{ goneGuest }

func (namedBots) Bot(context.Context, string) (voicecall.Bot, error) {
	return voicecall.Bot{Supported: true, RunID: "real"}, nil
}

type countTalk struct{ started []string }

func (c *countTalk) Started(_ context.Context, bot, _, _ string, _ time.Time) {
	c.started = append(c.started, bot)
}

func (*countTalk) Ended(string, time.Time) {}

func TestAGuestNeverFallsThroughToTheRealBots(t *testing.T) {
	ctx := context.Background()
	c := &core{guests: &meetingguest.Service{Dir: t.TempDir()}}
	b := guestBots{Bots: namedBots{}, guests: c.guests}
	if bot, err := b.Bot(ctx, "01ABC"); err != nil || bot.RunID != "real" {
		t.Error(bot, err)
	}
	gone := meetingguest.IDPrefix + "X"
	if bot, err := b.Bot(ctx, gone); err != nil || bot != (voicecall.Bot{}) {
		t.Error(bot, err)
	}
	for name, err := range map[string]error{
		"text": b.SendText(ctx, gone, "r", "/voice call"), "keys": b.SendKeys(ctx, gone, "r", "Enter"),
		"screen": second(b.Screen(ctx, gone, "r")), "composer": second(b.Composer(ctx, gone, "r")), "process": second(b.Process(ctx, gone, "r")),
		"lock": second(b.Lock(ctx, gone)), "pane": func() error {
			_, _, err := (&macHosts{c: c}).BotPane(ctx, voicecall.Owner{BotID: gone, RunID: "r"})
			return err
		}(),
	} {
		if !errors.Is(err, voicecall.ErrOtherRun) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (&callHost{c: c}).hostOf(ctx, gone); !errors.Is(err, errCallBotGone) {
		t.Error(err)
	}
	if !(&voicecall.Service{Bots: b, Timing: voicecall.DefaultTiming()}).HangUpLeftover(ctx, voicecall.Owner{BotID: gone, RunID: "r"}) {
		t.Error("the call of a guest that is gone is never settled")
	}
}

func second[T any](_ T, err error) error { return err }

func TestACallOfAGuestIsNotWrittenToAnyBotsChat(t *testing.T) {
	inner := &countTalk{}
	talk := guestTalk{inner}
	talk.Started(context.Background(), meetingguest.IDPrefix+"X", "r", "c1", time.Now())
	talk.Ended("c1", time.Now())
	talk.Started(context.Background(), "01ABC", "r", "c2", time.Now())
	if len(inner.started) != 1 || inner.started[0] != "01ABC" {
		t.Error(inner.started)
	}
}

func TestHiddenWorkspacesAreOnlyClosedByTheirOwnLabel(t *testing.T) {
	list := []ports.HerdrWorkspaceInfo{{ID: "a", Label: callMacLabel}, {ID: "b", Label: meetingguest.Label}, {ID: "c", Label: "project"}}
	for _, c := range []struct {
		id, label  string
		ours, open bool
	}{
		{"a", callMacLabel, true, true}, {"b", callMacLabel, false, true}, {"b", meetingguest.Label, true, true},
		{"a", meetingguest.Label, false, true}, {"c", meetingguest.Label, false, true}, {"d", meetingguest.Label, false, false},
	} {
		if ours, open := hiddenWorkspace(list, c.id, c.label); ours != c.ours || open != c.open {
			t.Errorf("%+v: %v %v", c, ours, open)
		}
	}
}

func TestTheGuestsClaudeIsFoundInItsPane(t *testing.T) {
	pid, name := int64(7), "/opt/bin/claude"
	for want, procs := range map[int][]ports.HerdrProcessInfo{
		7: {{Argv: []string{"sh"}, PID: new(int64)}, {Argv0: &name, PID: &pid}},
		0: {{Argv: []string{"/bin/sh", "claude"}, PID: &pid}, {PID: &pid}, {Argv: []string{"claude"}}},
	} {
		if got := claudePID(procs); got != want {
			t.Errorf("%d, not %d", got, want)
		}
	}
}
