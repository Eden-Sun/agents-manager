package bgstuck

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','alfa','claude','h','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','s','t');`

type sent struct {
	bot, text, crid string
	relay           prompt.RelaySrc
}

type recorder struct {
	mu       sync.Mutex
	prompts  []sent
	statuses []string
	fail     error
	got      chan struct{}
}

func (r *recorder) PromptFromAPIQueueIfBusy(_ context.Context, bot, text, crid string, _ []string, relay prompt.RelaySrc, _ bool, _ *string) (ports.PromptOut, error) {
	r.mu.Lock()
	r.prompts = append(r.prompts, sent{bot, text, crid, relay})
	r.mu.Unlock()
	if r.got != nil {
		r.got <- struct{}{}
	}
	return ports.PromptOut{}, r.fail
}

func (r *recorder) EmitBotStatus(_ context.Context, bot ports.BotID) {
	r.mu.Lock()
	r.statuses = append(r.statuses, bot)
	r.mu.Unlock()
}

func fixture(t *testing.T) (Deps, *recorder, *lcaux.BackgroundCounts, *portstest.FakeClock) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	clock := portstest.NewFakeClock(1_000_000)
	counts := lcaux.NewBackgroundCounts(clock)
	rec := &recorder{}
	return Deps{Store: store, Jobs: counts, Status: rec, Prompt: rec, Clock: clock}, rec, counts, clock
}

func TestNotifyDueSendsOneDaemonNoticePerStuckStretch(t *testing.T) {
	d, rec, counts, clock := fixture(t)
	counts.Record("r", 2)
	counts.Record("gone", 1)
	since := clock.NowUnixMS()
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 0 {
		t.Fatalf("nothing is stuck before the hour: %+v", rec.prompts)
	}
	clock.Advance(61 * time.Minute)
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 1 {
		t.Fatalf("prompts = %+v", rec.prompts)
	}
	p := rec.prompts[0]
	if p.bot != "b" || p.text != Text(2) || p.crid != ClientRequestID("r", int64(since)) {
		t.Fatalf("notice = %+v", p)
	}
	if !p.relay.Daemon || p.relay.QueueClass != ports.QueueClassDaemonNotice || p.relay.From == nil || *p.relay.From != "daemon" {
		t.Fatalf("relay = %+v", p.relay)
	}
	if len(rec.statuses) != 1 || rec.statuses[0] != "b" {
		t.Fatalf("statuses = %v", rec.statuses)
	}
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 1 {
		t.Fatal("a stretch is noticed only once")
	}
}

func TestNotifyDueKeepsGoingWhenTheQueueRefuses(t *testing.T) {
	d, rec, counts, clock := fixture(t)
	rec.fail = errors.New("unavailable")
	counts.Record("r", 1)
	clock.Advance(61 * time.Minute)
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 1 {
		t.Fatalf("prompts = %+v", rec.prompts)
	}
}

func TestRunPollsOnTheClockAndReturnsOnCancel(t *testing.T) {
	d, rec, counts, clock := fixture(t)
	rec.got = make(chan struct{}, 1)
	counts.Record("r", 3)
	clock.Advance(61 * time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Run(ctx, d)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(Poll)
	select {
	case <-rec.got:
	case <-time.After(10 * time.Second):
		t.Fatal("Run never notified after one poll")
	}
	clock.BlockUntilWaiters(1)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return on cancel")
	}
}
