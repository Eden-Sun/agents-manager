package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type parkedPaneSession struct {
	events.Sessions
	entered chan context.Context
}

func (s parkedPaneSession) Client(ctx context.Context, _, _ string) (events.Client, bool) {
	s.entered <- ctx
	<-ctx.Done()
	return nil, false
}

func TestLockedStopCancelsOnlyItsOwnPaneWatcher(t *testing.T) {
	w := l12Core(t, "")
	w.hosts.SetRunSession("r", "default")
	w.clock.hurry()
	r := w.events.registry
	defer r.StopAll()
	keys := []events.PaneKey{paneKey("local", "default", "%1"), paneKey("local", "default", "%2"), paneKey("local", "other", "%1"), paneKey("other", "default", "%1")}
	var watches []context.Context
	for _, key := range keys {
		s := parkedPaneSession{entered: make(chan context.Context, 1)}
		r.WatchPane(t.Context(), events.PaneWatch{Key: key, Sessions: s})
		select {
		case ctx := <-s.entered:
			watches = append(watches, ctx)
		case <-time.After(l6Deadline):
			t.Fatalf("watcher did not start: %v", key)
		}
	}
	l6Bounded(t, w, "stop", func(ctx context.Context) error {
		guard, err := w.state.BotLocks.LockBot(ctx, "b")
		if err != nil {
			return err
		}
		defer guard.Unlock()
		stopped, err := w.lcRun.stop.StopBotLocked(ctx, guard)
		if err != nil || !stopped || !guard.Held() {
			return fmt.Errorf("stopped=%v held=%v err=%v", stopped, guard.Held(), err)
		}
		return nil
	})
	for i, key := range keys {
		if r.HasWatcher(key) != (i != 0) || (watches[i].Err() == nil) != (i != 0) {
			t.Errorf("key=%v registered=%t err=%v", key, r.HasWatcher(key), watches[i].Err())
		}
	}
}

func TestShadowMoveToTabFailsWithoutChangingTheRun(t *testing.T) {
	c := shadowCore(t, nil)
	l12Exec(t, c, l12Seed+"UPDATE runs SET tab_id='original' WHERE id='r'")
	h := w7Handler(t, c)
	t.Setenv(deps.P2GroupsEnv, "bot-ops")
	before := c.deny.CallsFor("pane.move_to_tab")
	body := w7JSON(t, w7Call(h, http.MethodPost, "/api/bots/b/pane/move-to-tab", "{}"), http.StatusBadGateway)
	if body["error"] != "upstream" || c.deny.CallsFor("pane.move_to_tab") != before+1 {
		t.Fatalf("response=%v guard calls=%d", body, c.deny.CallsFor("pane.move_to_tab")-before)
	}
	l12Want(t, "tab", l12Rows(t, c, "SELECT tab_id FROM runs WHERE id='r'"), "original")
}
