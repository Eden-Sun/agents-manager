package bgstuck

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
	want := "[daemon 通知，不是新請求] 你有 2 個背景工作已持續超過 60 分鐘。請確認還需不需要：不需要就停掉（Claude 用 TaskStop；其他 CLI 用自己記下的 PID kill）；要長駐的請改放 herdr shell pane。AG Man 不會替你停，這一段只提醒這一次。"
	if p.bot != "b" || p.text != want || p.crid != "bg-stuck:r:1000000" || int64(since) != 1_000_000 {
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

func TestNotifyDueSendsTheNoticeAgainAfterTheQueueRefusedIt(t *testing.T) {
	d, rec, counts, clock := fixture(t)
	rec.fail = errors.New("unavailable")
	counts.Record("r", 1)
	clock.Advance(61 * time.Minute)
	NotifyDue(context.Background(), d)
	rec.fail = nil
	NotifyDue(context.Background(), d)
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 2 || rec.prompts[0].crid != rec.prompts[1].crid {
		t.Fatalf("one refused attempt, one delivered retry with the same request id: %+v", rec.prompts)
	}
}

func TestNotifyDueKeepsGoingWhenTheQueueRefuses(t *testing.T) {
	d, rec, counts, clock := fixture(t)
	rec.fail = errors.New("unavailable")
	if err := d.Store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p','bravo','codex','h2','t'); INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r2','b2','running','idle','pane2','s','t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	counts.Record("r", 1)
	counts.Record("r2", 1)
	clock.Advance(61 * time.Minute)
	NotifyDue(context.Background(), d)
	if len(rec.prompts) != 2 {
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
	waiting := make(chan struct{})
	go func() {
		clock.BlockUntilWaiters(1)
		close(waiting)
	}()
	select {
	case <-waiting:
	case <-rec.got:
		t.Fatal("Run must wait one poll before the first notice (Rust sleeps POLL first)")
	case <-time.After(10 * time.Second):
		t.Fatal("Run never waited on the clock")
	}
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
