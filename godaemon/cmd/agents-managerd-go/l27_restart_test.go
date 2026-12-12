package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l27Wait struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (w *l27Wait) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

type l27Bots struct {
	apicore.BotLifecycle
	calls                     atomic.Int32
	cancelAdmitted            atomic.Bool
	entered, release, waiting chan struct{}
	mode                      string
}

func (b *l27Bots) AdmitRestart(ctx context.Context, id string, opts ports.StartOpts) (*string, func(*string)) {
	if b.calls.Load() == 1 {
		ctx = &l27Wait{Context: ctx, waiting: b.waiting}
	}
	joined, finish := b.BotLifecycle.AdmitRestart(ctx, id, opts)
	if ctx.Err() != nil && (joined != nil || finish != nil) {
		b.cancelAdmitted.Store(true)
	}
	return joined, finish
}

func (b *l27Bots) RestartBotWith(ctx context.Context, id string, opts ports.StartOpts) (string, error) {
	if b.calls.Add(1) == 1 {
		close(b.entered)
		<-b.release
		switch b.mode {
		case "panic":
			panic("leader panicked")
		case "error", "cancel":
			return "", errors.New("leader failed")
		}
		return "first", nil
	}
	return "second", nil
}

func TestL27RestartWaitersShareSuccessRetryFailureAndRespectCancellation(t *testing.T) {
	for _, mode := range []string{"success", "error", "panic", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			e := b5Core(t)
			b := &l27Bots{entered: make(chan struct{}), release: make(chan struct{}), waiting: make(chan struct{}), mode: mode}
			e.runtime(func(rt *apicore.Runtime) { b.BotLifecycle = rt.Bots; rt.Bots = b })
			release := sync.OnceFunc(func() { close(b.release) })
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			start := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
				ch := make(chan *httptest.ResponseRecorder, 1)
				go func() { ch <- e.call(ctx, "POST", "/api/bots/b5-a/restart") }()
				return ch
			}
			leader := start(ctx)
			select {
			case <-b.entered:
			case <-ctx.Done():
				t.Fatal("leader did not start")
			}
			waiterCtx, drop := context.WithCancel(ctx)
			defer drop()
			waiter := start(waiterCtx)
			select {
			case <-b.waiting:
			case <-ctx.Done():
				t.Fatal("waiter did not join")
			}
			if mode == "cancel" {
				drop()
			} else {
				release()
			}
			var w *httptest.ResponseRecorder
			select {
			case w = <-waiter:
			case <-ctx.Done():
				t.Fatal("waiter still blocked")
			}
			release()
			l := <-leader
			e.wantNothingLeft(mode)
			check := func(r *httptest.ResponseRecorder, id string, joined bool) {
				var body struct {
					ID     string `json:"run_id"`
					Joined bool   `json:"coalesced"`
				}
				if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &body) != nil || body.ID != id || body.Joined != joined {
					t.Fatalf("response %d %s", r.Code, r.Body)
				}
			}
			if mode == "success" {
				check(l, "first", false)
				check(w, "first", true)
			} else {
				if l.Code < 500 {
					t.Fatalf("leader %d %s", l.Code, l.Body)
				}
				if mode == "cancel" {
					if w.Code < 400 || b.cancelAdmitted.Load() {
						t.Fatalf("cancelled waiter admitted=%t %d %s", b.cancelAdmitted.Load(), w.Code, w.Body)
					}
				} else {
					check(w, "second", false)
				}
			}
			want := int32(1)
			if mode == "error" || mode == "panic" {
				want = 2
			}
			if b.calls.Load() != want {
				t.Fatalf("restarts=%d want %d", b.calls.Load(), want)
			}
		})
	}
}
