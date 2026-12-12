package main

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type w78Lines struct {
	got []hookrecv.HookBody
}

func (l *w78Lines) ProcessLocked(_ context.Context, _ ports.BotLockGuard, b hookrecv.HookBody) error {
	l.got = append(l.got, b)
	return nil
}

func TestTheWiredStatuslineSinkDropsBeforeRuntimeAndSubmitsOnceAfter(t *testing.T) {
	c := shadowCore(t, nil)
	sink := c.api.runtime.Hooks
	var logged bytes.Buffer
	oldLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLog) })

	c.events.runtime = nil
	sink.OfferStatusline(hookrecv.HookBody{BotID: "before-wiring", Provider: "claude"})
	if !bytes.Contains(logged.Bytes(), []byte("level=WARN")) || !bytes.Contains(logged.Bytes(), []byte("bot=before-wiring")) {
		t.Fatalf("missing warning for the dropped statusline: %s", &logged)
	}
	p, tasks := &w78Lines{}, &portstest.FakeBgTasks{}
	lines := events.NewStatusLines(c.rt.BotLock, p, tasks)
	c.events.runtime = &eventsRuntime{c: c, statusLines: lines}
	sink.OfferStatusline(hookrecv.HookBody{BotID: "after-wiring", Provider: "claude"})
	tasks.Wait()
	if len(p.got) != 1 || p.got[0].BotID != "after-wiring" || p.got[0].Provider != "claude" || lines.Spawned() != 1 {
		t.Fatalf("runtime got %v, spawned=%d", p.got, lines.Spawned())
	}
}
