package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

type w75Bots struct {
	apicore.BotLifecycle
	work func(ctx context.Context, bot string)
	err  error
}

func (b *w75Bots) WakeIdleSleep(context.Context, string, string) (bool, error) { return false, nil }

func (b *w75Bots) StartBotWith(ctx context.Context, bot string, _ ports.StartOpts) (string, error) {
	b.work(ctx, bot)
	return "", b.err
}

func (b *w75Bots) RestartBotWith(ctx context.Context, bot string, _ ports.StartOpts) (string, error) {
	b.work(ctx, bot)
	return "", b.err
}

type w75Intents struct {
	apicore.DeleteIntents
	work func(ctx context.Context, subject string)
}

func (i w75Intents) Begin(ctx context.Context, kind, subject, host string, payload map[string]any) (string, error) {
	i.work(ctx, subject)
	return i.DeleteIntents.Begin(ctx, kind, subject, host, payload)
}

var w75Jobs = []struct{ name, method, path, subject string }{
	{"delete a bot", http.MethodDelete, "/api/bots/b5-a", "b5-a"},
	{"delete a project", http.MethodDelete, "/api/projects/b5-p", "b5-p"},
	{"start", http.MethodPost, "/api/bots/b5-a/start", "b5-a"},
	{"restart", http.MethodPost, "/api/bots/b5-a/restart", "b5-a"},
}

func w75Core(t *testing.T, work func(context.Context, string)) *b5Env {
	t.Helper()
	e := b5Core(t)
	e.runtime(func(rt *apicore.Runtime) {
		rt.Bots = &w75Bots{BotLifecycle: rt.Bots, work: work, err: errors.New("w75 did not start it")}
		rt.Intents = w75Intents{rt.Intents, work}
	})
	return e
}

func (e *b5Env) call(ctx context.Context, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, method, "http://127.0.0.1"+path, nil)
	r.Header.Set("X-AM-Token", bp1UIToken)
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func (e *b5Env) wantNothingLeft(what string) {
	e.t.Helper()
	if left := e.c.state.Background.WaitFor(20 * time.Second); len(left) != 0 {
		e.t.Errorf("%s: still running: %v", what, left)
	}
}

func TestDetachedWorkFinishesAfterItsCallerLeftAndLeavesNoGoroutine(t *testing.T) {
	for _, job := range w75Jobs {
		t.Run(job.name, func(t *testing.T) {
			gate, seen := racepoint.NewGate(), make(chan error, 1)
			e := w75Core(t, func(ctx context.Context, _ string) {
				gate.Hold(ctx)
				seen <- ctx.Err()
			})
			ctx, drop := context.WithCancel(t.Context())
			defer drop()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- e.call(ctx, job.method, job.path) }()
			<-gate.Reached()
			drop()
			select {
			case <-answered:
			case <-time.After(20 * time.Second):
				t.Error("the caller is gone but its request still waits for the work")
			}
			gate.Release()
			if err := <-seen; err != nil {
				t.Errorf("the work saw the caller leave: %v", err)
			}
			e.wantNothingLeft("the caller left first")
			if job.method == http.MethodDelete && (e.intents(strings.ReplaceAll(strings.ReplaceAll(job.name, " a ", " "), " ", "_"), job.subject) != "done" || e.deleted() == 0) {
				t.Errorf("the delete was not finished: %d deleted", e.deleted())
			}
		})
	}
}

func TestDetachedWorkThatIsDoneFirstIsAnsweredAndLeavesNoGoroutine(t *testing.T) {
	for _, job := range w75Jobs {
		t.Run(job.name, func(t *testing.T) {
			e := w75Core(t, func(context.Context, string) {})
			w := e.call(t.Context(), job.method, job.path)
			e.wantNothingLeft("the work was done first")
			if job.method == http.MethodDelete {
				if w.Code != http.StatusOK || e.deleted() == 0 {
					t.Errorf("%d %s, %d deleted", w.Code, w.Body, e.deleted())
				}
			} else if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "w75 did not start it") {
				t.Errorf("the answer is not the work's own: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestDetachedWorkThatPanicsIsAnsweredAsUpstreamAndFreesTheBot(t *testing.T) {
	for _, job := range w75Jobs {
		t.Run(job.name, func(t *testing.T) {
			panicking := true
			e := w75Core(t, func(context.Context, string) {
				if panicking {
					panic("w75 boom")
				}
			})
			w := e.call(t.Context(), job.method, job.path)
			if body := e.json(w); w.Code != http.StatusBadGateway || body["error"] != "upstream" || !strings.Contains(w.Body.String(), "panicked with message") || !strings.Contains(w.Body.String(), "w75 boom") {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			e.wantNothingLeft("the work panicked")
			panicking = false
			ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
			defer stop()
			again := e.call(ctx, job.method, job.path)
			if ctx.Err() != nil || strings.Contains(again.Body.String(), "boom") || strings.Contains(again.Body.String(), "coalesced") {
				t.Errorf("the bot is still held by the work that panicked: %v %d %s", ctx.Err(), again.Code, again.Body)
			}
			if job.method == http.MethodDelete && again.Code != http.StatusOK {
				t.Errorf("the second delete: %d %s", again.Code, again.Body)
			}
		})
	}
}
