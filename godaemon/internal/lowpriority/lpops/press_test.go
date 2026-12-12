package lpops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

const t0 = ports.UnixMillis(1_765_000_000_000)

type fakeClient struct {
	mu     sync.Mutex
	screen string
	reads  []string
	err    error
}

func (c *fakeClient) Fence() ports.HostFence { return ports.HostFence{HostID: "local"} }
func (c *fakeClient) PaneRead(_ context.Context, pane, source string, lines uint32) (prompt.PaneRead, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads = append(c.reads, pane+"|"+source+"|"+itoa(lines))
	return prompt.PaneRead{PaneID: pane, Source: source, Text: c.screen}, c.err
}
func (c *fakeClient) ReadStyled(context.Context, string, string, uint32) (string, error) {
	return "", errors.New("unused")
}
func (c *fakeClient) PaneSendKeys(context.Context, string, []string) error {
	return errors.New("unused")
}
func (c *fakeClient) PaneSendText(context.Context, string, string) error { return errors.New("unused") }
func (c *fakeClient) AgentGet(context.Context, string) (*herdr.AgentInfo, error) {
	return nil, errors.New("unused")
}
func (c *fakeClient) AgentSendKeys(context.Context, string, []string) error {
	return errors.New("unused")
}

func (c *fakeClient) readLog() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.reads...)
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

type fakes struct {
	hit     *quota.LimitHit
	hitErr  error
	sendErr error
	sends   []string
	client  *fakeClient
	spawned []func(context.Context)
	spawnCx []context.Context
}

func (f *fakes) TryLimitHitForBot(_ context.Context, bot db.Bot) (*quota.LimitHit, error) {
	return f.hit, f.hitErr
}
func (f *fakes) LowPriority(_ context.Context, bot string) (prompt.LoginOut, error) {
	f.sends = append(f.sends, bot)
	if f.sendErr != nil {
		return prompt.LoginOut{}, f.sendErr
	}
	return prompt.LoginOut{RunID: "r-" + bot, Kind: "claude", Command: lowpriority.Command}, nil
}
func (f *fakes) ClientForRun(context.Context, db.Run) (prompt.Client, error) { return f.client, nil }
func (f *fakes) PaneTargetStale(context.Context, prompt.Client, db.Run) bool { return false }
func (f *fakes) Go(ctx context.Context, _ string, fn func(context.Context)) {
	f.spawned = append(f.spawned, fn)
	f.spawnCx = append(f.spawnCx, ctx)
}

func shadow(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(p, liveDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const seedBot = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('%s','p','n','claude','h','t');
`

func env(t *testing.T, bot, extra string) (*Ops, *fakes, *portstest.FakeClock) {
	t.Helper()
	store := shadow(t, strings.ReplaceAll(seedBot, "%s", bot)+extra)
	f := &fakes{client: &fakeClient{}}
	clock := portstest.NewFakeClock(t0)
	o, err := New(Deps{Store: store, Limits: f, Sender: f, Runs: f, Clock: clock, Spawn: f})
	if err != nil {
		t.Fatal(err)
	}
	return o, f, clock
}

func iso(ms ports.UnixMillis) string { return time.UnixMilli(int64(ms)).UTC().Format(isoLayout) }

func TestPressStartsWithTheLimitHitsUntilThenStopsOnTheSecondPress(t *testing.T) {
	o, f, _ := env(t, "lp-start", "")
	until := "2030-01-01T00:00:00.000Z"
	f.hit = &quota.LimitHit{Until: &until}
	act, run, err := o.Press(ctx, db.Bot{ID: "lp-start"})
	if err != nil || act != lowpriority.Start || run != "r-lp-start" {
		t.Fatalf("first press: %v %q %v", act, run, err)
	}
	if st := lowpriority.StateOf("lp-start"); !st.Active || st.Until == nil || *st.Until != until {
		t.Fatalf("start must take the hit's until: %+v", st)
	}
	act, _, err = o.Press(ctx, db.Bot{ID: "lp-start"})
	if err != nil || act != lowpriority.Stop {
		t.Fatalf("second press: %v %v", act, err)
	}
	if st := lowpriority.StateOf("lp-start"); st.Active || st.Until != nil {
		t.Fatalf("stop clears the state: %+v", st)
	}
	if len(f.sends) != 2 || len(f.spawned) != 2 {
		t.Fatalf("each press sends once and schedules one screen read: %v %d", f.sends, len(f.spawned))
	}
}

func TestAnUnreadableOrMissingLimitHitFallsBackToFiveHours(t *testing.T) {
	for i, f0 := range []fakes{{hitErr: errors.New("quota down")}, {}} {
		bot := "lp-nohit-" + itoa(uint32(i+1))
		o, f, _ := env(t, bot, "")
		f.hitErr = f0.hitErr
		act, _, err := o.Press(ctx, db.Bot{ID: bot})
		if err != nil || act != lowpriority.Start {
			t.Fatalf("%s: %v %v", bot, act, err)
		}
		if st := lowpriority.StateOf(bot); st.Until == nil || *st.Until != iso(t0+5*3600*1000) {
			t.Fatalf("%s: until must be now+5h, got %+v", bot, st)
		}
	}
}

func TestAnExpiredStateStartsAgainAndAFailedSendChangesNothing(t *testing.T) {
	o, f, clock := env(t, "lp-fail", "")
	past := iso(t0 - 1)
	lowpriority.MarkStarted("lp-fail", &past, clock.Now())
	f.sendErr = &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"reason": "agent_busy"}}
	act, run, err := o.Press(ctx, db.Bot{ID: "lp-fail"})
	if err != f.sendErr || run != "" || act != lowpriority.Start {
		t.Fatalf("a failed send returns the lifecycle error as is: %v %q %v", act, run, err)
	}
	if st := lowpriority.StateOf("lp-fail"); !st.Active || *st.Until != past {
		t.Fatalf("a failed send leaves the state alone: %+v", st)
	}
	if len(f.spawned) != 0 {
		t.Fatal("a failed send schedules no screen read")
	}
}

func TestTheScreenIsReadTwoSecondsLaterFromTheActiveRunsPaneEvenAfterTheRequestEnds(t *testing.T) {
	o, f, clock := env(t, "lp-obs", "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','lp-obs','running','idle','w1:p2','s','t');")
	f.client.screen = "x\n⎿  You've used this week's lower-priority allowance\n"
	reqCtx, cancel := context.WithCancel(ctx)
	if _, _, err := o.Press(reqCtx, db.Bot{ID: "lp-obs"}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if len(f.spawned) != 1 || f.spawnCx[0].Err() != nil {
		t.Fatal("the screen read must outlive the request")
	}
	done := make(chan struct{})
	go func() { f.spawned[0](f.spawnCx[0]); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for clock.Waiters() == 0 {
		select {
		case <-done:
			t.Fatal("the observer read the screen without waiting for the delay")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the observer never started its delay")
		}
		time.Sleep(time.Millisecond)
	}
	clock.Advance(ObserveDelay - time.Millisecond)
	if len(f.client.readLog()) != 0 {
		t.Fatal("read before the delay")
	}
	clock.Advance(time.Millisecond)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the observer never finished")
	}
	if got := f.client.readLog(); len(got) != 1 || got[0] != "w1:p2|recent_unwrapped|160" {
		t.Fatalf("reads = %v", got)
	}
	if st := lowpriority.StateOf("lp-obs"); !st.Exhausted || st.Active {
		t.Fatalf("the screen reading must land in the state: %+v", st)
	}
}

func TestTheObserverReadsNothingWithoutAnActiveRunOrPane(t *testing.T) {
	for _, c := range []struct{ bot, seed string }{
		{"lp-norun", ""},
		{"lp-nopane", "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','lp-nopane','running','idle',NULL,'s','t');"},
	} {
		o, f, _ := env(t, c.bot, c.seed)
		f.client.screen = "Lower-priority mode is back on"
		if err := o.observeNow(ctx, c.bot); err != nil {
			t.Fatalf("%s: %v", c.bot, err)
		}
		if len(f.client.readLog()) != 0 {
			t.Fatalf("%s: read %v", c.bot, f.client.readLog())
		}
	}
}

func TestNewRefusesNilDeps(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
}

func TestPressFollowsRustsLowPriorityOps(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/low_priority_ops.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		"const OBSERVE_DELAY: std::time::Duration = std::time::Duration::from_secs(2);",
		"let hit = crate::runners::quota::try_limit_hit_for_bot(app, bot).await.ok().flatten();\n    press_with(app, bot, hit.and_then(|h| h.until)).await",
		"let action = low_priority::action_for(&low_priority::state(&bot.id), &db::now());\n    let out = lifecycle::low_priority(app, &bot.id).await?;",
		"Action::Start => low_priority::mark_started(&bot.id, until, chrono::Utc::now()),\n        Action::Stop => low_priority::mark_stopped(&bot.id),",
		"schedule_observe(app, &bot.id);",
		"let Some(run) = db::active_run(&app.db, bot_id).await.map_err(|e| anyhow::anyhow!(\"{e:?}\"))? else { return Ok(()) };",
		"let Some(pane) = run.pane_id.clone() else { return Ok(()) };",
		"let read = client.pane_read(&pane, \"recent_unwrapped\", 160).await?;",
		"low_priority::observe_screen(bot_id, &read.text, chrono::Utc::now());",
	} {
		if !strings.Contains(string(src), f) {
			t.Fatalf("low_priority_ops.rs no longer has %q", f)
		}
	}
	if ObserveDelay != 2*time.Second || observeSrc != "recent_unwrapped" || observeLines != 160 {
		t.Fatal("observe constants drifted from Rust")
	}
}
