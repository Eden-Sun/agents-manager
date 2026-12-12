package pendingquestion

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
)

func TestCanceledClaudeTailReadDoesNotPublishToTheSharedCache(t *testing.T) {
	g := newRemoteRig()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.f.set(func(f *fakeRemote) { f.onRead = func(*fakeRemote) { cancel() } })
	if log, ok, fresh := g.r.PendingTail(ctx, g.bot, g.run, "far"); log != "" || ok || fresh {
		t.Fatalf("cancelled request: log=%q ok=%v fresh=%v", log, ok, fresh)
	}
	g.f.set(func(f *fakeRemote) {
		f.onRead = nil
		f.tail = askLine("toolu_new")
	})
	log, ok, fresh := g.tail()
	if log != askLine("toolu_new") || !ok || !fresh || !slices.Equal(g.f.sessions, []string{
		remoteSID + ":" + strconv.FormatInt(TailBytes, 10), remoteSID + ":" + strconv.FormatInt(TailBytes, 10),
	}) {
		t.Fatalf("next request: log=%q ok=%v fresh=%v reads=%v", log, ok, fresh, g.f.sessions)
	}
}

func TestAClaudeReadPanicImmediatelyReleasesTheWaitingCaller(t *testing.T) {
	store := &TailCache{}
	tasks := appstate.NewBackground()
	ctx, stop := context.WithCancel(t.Context())
	defer tasks.Wait()
	defer stop()
	at := time.Unix(1_000_000, 0)
	started, waiting, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	type answer struct {
		log       string
		ok, fresh bool
	}
	read := func(clock func() time.Time, fetch func() (string, bool)) <-chan answer {
		out := make(chan answer, 1)
		go func() {
			v, ok, fresh := store.ReadThrough(ctx, "same-run", clock, fetch)
			out <- answer{v, ok, fresh}
		}()
		return out
	}
	first := read(func() time.Time { return at }, func() (string, bool) {
		return Bounded(ctx, tasks, time.Hour, func(context.Context) (string, bool, error) {
			close(started)
			<-release
			panic("fixture Claude reader panic")
		})
	})
	timeout, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-timeout.Done():
			t.Fatal(timeout.Err())
		}
	}
	await(started)
	var waiterStarted sync.Once
	second := read(func() time.Time {
		waiterStarted.Do(func() { close(waiting) })
		return at
	}, func() (string, bool) { return "unexpected second fetch", true })
	await(waiting)
	unblock()
	for _, a := range []struct {
		ch   <-chan answer
		want answer
	}{{first, answer{fresh: true}}, {second, answer{}}} {
		select {
		case got := <-a.ch:
			if got != a.want {
				t.Errorf("got %+v want %+v", got, a.want)
			}
		case <-timeout.Done():
			t.Fatal("reader panic did not wake the client before the reader deadline")
		}
	}
}
