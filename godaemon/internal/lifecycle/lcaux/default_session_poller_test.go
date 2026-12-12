package lcaux

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestDefaultSessionPollerWaitsAnIntervalBeforeEverySync(t *testing.T) {
	clock := portstest.NewFakeClock(1791115200000)
	calls := make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		DefaultSessionPoller{Clock: clock, Sync: func(context.Context) error {
			calls <- struct{}{}
			return nil
		}}.Run(ctx)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(DefaultSessionPollInterval - time.Millisecond)
	select {
	case <-calls:
		t.Fatal("the first sync waits a full interval")
	default:
	}
	clock.Advance(time.Millisecond)
	<-calls
	clock.BlockUntilWaiters(1)
	clock.Advance(DefaultSessionPollInterval)
	<-calls
	clock.BlockUntilWaiters(1)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the poller must leave when the daemon shuts down")
	}
	if len(calls) != 0 {
		t.Fatal("no sync after shutdown")
	}
}

func TestDefaultSessionPollerStopsWithoutSyncingWhenAlreadyCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	DefaultSessionPoller{Clock: portstest.NewFakeClock(0), Sync: func(context.Context) error {
		t.Fatal("no sync after shutdown")
		return nil
	}}.Run(ctx)
}

func TestDefaultSessionPollLogsAFailureOnceUntilItChanges(t *testing.T) {
	absent := &herdr.HerdrUnreachable{Socket: "/x/herdr.sock", Err: fs.ErrNotExist}
	var last *string
	step := func(err error, want defaultSessionPollLog) {
		t.Helper()
		var got defaultSessionPollLog
		got, last = noteDefaultSessionPoll(last, err)
		if got != want {
			t.Fatalf("%v: got %d want %d", err, got, want)
		}
	}
	step(absent, defaultSessionPollAbsent)
	step(errors.New("agent.list failed"), defaultSessionPollWarn)
	step(errors.New("agent.list failed"), defaultSessionPollQuiet)
	step(absent, defaultSessionPollAbsent)
	step(errors.New("agent.list failed"), defaultSessionPollQuiet)
	step(errors.New("db locked"), defaultSessionPollWarn)
	step(nil, defaultSessionPollQuiet)
	if last != nil {
		t.Fatal("a successful sync forgets the last error")
	}
	step(errors.New("db locked"), defaultSessionPollWarn)
}

func TestDefaultSessionPollerMatchesRustSource(t *testing.T) {
	b, err := os.ReadFile("../../../../daemon/src/runners/default_session.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if DefaultSessionPollInterval != 8*time.Second {
		t.Fatal("interval drifted")
	}
	for _, lit := range []string{
		`const POLL_INTERVAL: Duration = Duration::from_secs(8);`,
		`crate::background_loop::spawn_restartable(&app, "default session poller", {`,
		`_ = shutdown.cancelled() => return,
                _ = tokio::time::sleep(POLL_INTERVAL) => {}`,
		`if session_absent(&e) {
                    tracing::debug!(session = SESSION, error = %format!("{e:#}"), "default session not running");
                    continue;
                }`,
		`if last_error.as_deref() != Some(message.as_str()) {
                    tracing::warn!(session = SESSION, error = %message, "default session poll failed");
                    last_error = Some(message);
                }`,
		`} else {
                last_error = None;
            }`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("default_session.rs drifted: %s", lit)
		}
	}
}
