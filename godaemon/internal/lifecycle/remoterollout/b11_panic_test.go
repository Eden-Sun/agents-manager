package remoterollout

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
)

type pendingWaiterContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *pendingWaiterContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestACodexReadPanicImmediatelyReleasesTheWaitingCaller(t *testing.T) {
	p := pendingSetup(t)
	s := &pendingSlot{lock: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiter := &pendingWaiterContext{Context: ctx, waiting: make(chan struct{})}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	type answer struct {
		title string
		ok    bool
	}
	read := func(ctx context.Context, fetch func(context.Context) ([]codexasync.AsyncQuestion, bool)) <-chan answer {
		out := make(chan answer, 1)
		go func() {
			qs, ok := p.r.readThrough(ctx, s, fetch)
			out <- answer{titles(qs), ok}
		}()
		return out
	}
	first := read(ctx, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		close(started)
		<-release
		panic("fixture Codex reader panic")
	})
	timeout, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-timeout.Done():
			t.Fatal(timeout.Err())
		}
	}
	await(started)
	second := read(waiter, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		return []codexasync.AsyncQuestion{{Title: "unexpected second fetch"}}, true
	})
	await(waiter.waiting)
	unblock()
	for _, ch := range []<-chan answer{first, second} {
		select {
		case got := <-ch:
			if got != (answer{}) {
				t.Errorf("read after panic=%+v", got)
			}
		case <-timeout.Done():
			t.Fatal("reader panic left the caller waiting")
		}
	}
}
