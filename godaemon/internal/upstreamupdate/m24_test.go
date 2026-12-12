package upstreamupdate

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestARunningBotAloneMakesItsLoggedOutCLIAutoInstallable(t *testing.T) {
	e := newRunnerEnv(t)
	e.auto = []string{"claude"}
	e.tools["local"] = *hostTools([]defaultLogin{{"claude", bp(false)}}, nil)
	e.r.TickAndAutoInstall(t.Context())
	if len(e.install.calls) != 0 {
		t.Fatal(e.install.calls)
	}
	if err := e.live.Store.Write(t.Context(), func(q db.CoreConn) error {
		_, err := q.ExecContext(t.Context(), inUseSeed+`
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('bot','p1','bot','claude','fake','t');
INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('run','bot','running','working','t');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.r.TickAndAutoInstall(t.Context())
	if !slices.Equal(e.install.calls, []string{"cli:local:claude:2.1.283"}) {
		t.Fatalf("installs %v", e.install.calls)
	}
}

func TestAutoUpdateWaitsOneMinuteThenTenMinutesBetweenRounds(t *testing.T) {
	e := newRunnerEnv(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var rounds atomic.Int32
		e.r.AutoKinds = func(context.Context) []string { rounds.Add(1); return []string{"claude"} }
		done := make(chan struct{})
		go func() { defer close(done); e.r.Run(ctx) }()
		synctest.Wait()
		advance := func(d time.Duration, want int32) {
			t.Helper()
			<-time.After(d)
			synctest.Wait()
			if got := rounds.Load(); got != want {
				t.Fatalf("after advancing %s, got %d rounds, want %d", d, got, want)
			}
		}
		advance(59*time.Second, 0)
		advance(time.Second, 1)
		advance(599*time.Second, 1)
		advance(time.Second, 2)
		cancel()
		<-done
		synctest.Wait()
		advance(600*time.Second, 2)
		if !slices.Equal(e.install.calls, []string{"cli:local:claude:2.1.283"}) {
			t.Fatalf("installs %v", e.install.calls)
		}
	})
}
