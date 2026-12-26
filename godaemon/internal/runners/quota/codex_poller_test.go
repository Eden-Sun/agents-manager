package quota

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type codexStore struct {
	set  map[string]qm.Quota
	errs int
}

func (s *codexStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	if s.errs > 0 {
		s.errs--
		return errors.New("host superseded")
	}
	s.set[qm.QuotaKey(host, base)] = q
	return nil
}

func (s *codexStore) Get(k string) (qm.Quota, bool) { q, ok := s.set[k]; return q, ok }

func (s *codexStore) SetErrorReason(host, base, reason string, _ *qm.Fence) bool {
	key := qm.QuotaKey(host, base)
	q, ok := s.set[key]
	if !ok {
		q = qm.Quota{Source: "codex-app-server", Host: host}
	}
	r := reason
	q.ErrorReason = &r
	s.set[key] = q
	return true
}

type codexFixture struct {
	d       *CodexDeps
	store   *codexStore
	screens map[string]string
	runs    []CodexPaneRun
	rpcs    []string
	footers []string
	now     time.Time
	rpcErr  error
	rpcResp any
}

func codexScreen(five int) string {
	return "\n› Ask Codex\n  gpt-6-astra low · /tmp · Context 20% used · 5h " + strconv.Itoa(five) + "% left · weekly 65% left\n"
}

func rateLimits(five, week float64) any {
	return map[string]any{"rateLimits": map[string]any{
		"primary":   map[string]any{"usedPercent": five, "windowDurationMins": float64(300), "resetsAt": float64(1789000000)},
		"secondary": map[string]any{"usedPercent": week, "windowDurationMins": float64(10080), "resetsAt": float64(1789500000)},
	}}
}

func newCodexFixture(t *testing.T) *codexFixture {
	t.Helper()
	f := &codexFixture{store: &codexStore{set: map[string]qm.Quota{}}, screens: map[string]string{}, now: time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC), rpcResp: rateLimits(12, 34)}
	path := "/usr/bin/codex"
	f.d = &CodexDeps{
		Fence: func(_ context.Context, h string) (*ports.HostFence, error) {
			return &ports.HostFence{HostID: ports.HostID(h), Generation: 1}, nil
		},
		IsCurrent: func(context.Context, ports.HostFence) bool { return true },
		Tools: toolsMap{
			"m4p":     {Tools: map[string]tools.ToolInfo{"codex": {Installed: true, Path: &path}}},
			"nocodex": {Tools: map[string]tools.ToolInfo{}},
		},
		Detect: func(context.Context, string) error { t.Error("already detected"); return nil },
		RPC: func(_ context.Context, host string, home *string, method string, _ any) (any, error) {
			h := ""
			if home != nil {
				h = *home
			}
			f.rpcs = append(f.rpcs, host+"|"+h+"|"+method)
			return f.rpcResp, f.rpcErr
		},
		IdentityHome: func(_ context.Context, _ string, identity *string, _, _ string) (*string, error) {
			h := "/home/r/.codex-" + *identity
			return &h, nil
		},
		Identities: func(context.Context, string) []tools.Identity {
			return []tools.Identity{
				{Name: "co0", Kind: "codex", Env: map[string]string{}},
				{Name: "co1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "~/.codex-co1"}},
				{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "x"}},
			}
		},
		Base: func(_, kind string, identity *string) string {
			if identity != nil && *identity == "co1" {
				return kind + ":co1"
			}
			return kind
		},
		Store:        f.store,
		Runs:         func(context.Context, string) ([]CodexPaneRun, error) { return f.runs, nil },
		ReadPane:     func(_ context.Context, _ ports.HostFence, p string) (string, error) { return f.screens[p], nil },
		RecordFooter: func(_ context.Context, run, _ string) { f.footers = append(f.footers, run) },
		Sightings:    NewSightings(),
		Now:          func() time.Time { return f.now },
	}
	return f
}

func codexFiveUsed(t *testing.T, f *codexFixture) float64 {
	t.Helper()
	q, ok := f.store.Get("codex")
	if !ok || q.FiveHour == nil {
		t.Fatal("no codex quota")
	}
	return q.FiveHour.UsedPct
}

func TestCodexStatuslineReadingUpdatesTheWindow(t *testing.T) {
	f := newCodexFixture(t)
	fresh, old := "2026-09-15T09:00:00Z", "2026-09-15T03:00:00Z"
	f.runs = []CodexPaneRun{{RunID: "fresh", PaneID: "pf", ScreenAt: &fresh}, {RunID: "old", PaneID: "po", ScreenAt: &old}}
	f.screens["po"], f.screens["pf"] = codexScreen(100), codexScreen(93)
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 1 || codexFiveUsed(t, f) != 7 {
		t.Fatal("93% left 那顆較新", n)
	}
	f.screens["pf"] = "• Compacting context (1m 17s • esc to interrupt)\n"
	f.screens["po"] = codexScreen(88)
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 1 || codexFiveUsed(t, f) != 12 {
		t.Fatal(n)
	}
	before := f.store.set["codex"].UpdatedAt
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 0 || f.store.set["codex"].UpdatedAt != before {
		t.Fatal("畫面沒變就不算一次讀數", n)
	}
	f.screens["po"] = codexScreen(70)
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 1 || codexFiveUsed(t, f) != 30 {
		t.Fatal(n)
	}
	if strings.Join(f.footers, ",") != "fresh,old,fresh,old,fresh,old,fresh,old" {
		t.Fatal("every read pane feeds its run footer", f.footers)
	}
}

func TestAnIdleCodexPaneCorrectsALaggingServerButNotANewerWindow(t *testing.T) {
	f := newCodexFixture(t)
	now := f.now
	turn := func(ago time.Duration) {
		s := qm.FormatTime(now.Add(-ago))
		f.runs = []CodexPaneRun{{RunID: "r", PaneID: "p", ScreenAt: &s}}
	}
	server := func(used float64, resets time.Time) qm.Quota {
		r5, r7 := qm.FormatTime(resets), qm.FormatTime(now.Add(72*time.Hour))
		return qm.Quota{FiveHour: &qm.Window{UsedPct: used, ResetsAt: &r5}, SevenDay: &qm.Window{UsedPct: 35, ResetsAt: &r7}, Source: "codex-app-server", Host: qm.LocalHost}
	}
	turn(10 * time.Minute)
	f.store.set["codex"] = server(0, now.Add(4*time.Hour))
	f.screens["p"] = codexScreen(90)
	f.d.RefreshFromPanes(context.Background(), qm.LocalHost)
	if codexFiveUsed(t, f) != 10 {
		t.Fatal(codexFiveUsed(t, f))
	}
	f.store.set["codex"] = server(0, now.Add(4*time.Hour))
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 1 || codexFiveUsed(t, f) != 10 {
		t.Fatal("落後的 app-server 不能讓量表停在偏滿", n)
	}
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 0 {
		t.Fatal(n)
	}
	turn(3 * time.Hour)
	f.store.set["codex"] = server(5, now.Add(4*time.Hour))
	if n := f.d.RefreshFromPanes(context.Background(), qm.LocalHost); n != 0 || codexFiveUsed(t, f) != 5 {
		t.Fatal("重置之前的畫面不能把量表蓋回去", n)
	}
}

func TestACodexPaneReadingFromASupersededHostIsNotPublished(t *testing.T) {
	f := newCodexFixture(t)
	f.runs = []CodexPaneRun{{RunID: "r", PaneID: "p"}, {RunID: "r2", PaneID: "p2", Identity: strp("co1")}}
	f.screens["p"], f.screens["p2"] = codexScreen(90), codexScreen(80)
	f.store.errs = 1
	if n := f.d.RefreshFromPanes(context.Background(), "cx"); n != 0 || len(f.store.set) != 0 {
		t.Fatal("換掉的主機上的讀數不算寫入，這一輪停下", n, f.store.set)
	}
}

func strp(s string) *string { return &s }

func TestARemoteHostWithoutCodexReportsNotInstalledWithoutAnRPC(t *testing.T) {
	f := newCodexFixture(t)
	if ok, err := f.d.RefreshCodex(context.Background(), "nocodex"); ok || err != nil || len(f.rpcs) != 0 {
		t.Fatal(ok, err, f.rpcs)
	}
	f.rpcErr = errors.New("codex is not installed on local")
	if ok, err := f.d.RefreshCodex(context.Background(), qm.LocalHost); ok || err != nil {
		t.Fatal("本機沒裝也是 Ok(false)", ok, err)
	}
}

func TestRefreshCodexAsksEachIdentityWithItsOwnCodexHome(t *testing.T) {
	f := newCodexFixture(t)
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if strings.Join(f.rpcs, ",") != "m4p||account/rateLimits/read,m4p|/home/r/.codex-co1|account/rateLimits/read" {
		t.Fatal(f.rpcs)
	}
	if q, ok := f.store.Get("m4p/codex"); !ok || q.FiveHour.UsedPct != 12 {
		t.Fatal(q)
	}
	if _, ok := f.store.Get("m4p/codex:co1"); !ok {
		t.Fatal("co1 有自己的 CODEX_HOME：寫進自己的 key")
	}
	f.rpcResp = map[string]any{"weird": true}
	if _, err := f.d.RefreshCodex(context.Background(), "m4p"); err == nil || err.Error() != `unexpected rateLimits shape: {"weird":true}` {
		t.Fatal(err)
	}
}

func TestTheCodexPollerAsksTheServerOnlyWhenAskedTo(t *testing.T) {
	f := newCodexFixture(t)
	f.d.PollOnce(context.Background(), []string{"m4p"}, false)
	if len(f.rpcs) != 0 {
		t.Fatal(f.rpcs)
	}
	f.d.PollOnce(context.Background(), []string{"m4p"}, true)
	if len(f.rpcs) == 0 {
		t.Fatal("server asked")
	}
	if qm.CodexPanePoll != 60*time.Second || qm.CodexPoll != 300*time.Second {
		t.Fatal("SPEC §14.2：狀態列每 60 秒讀一次")
	}
}

const codexSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/w/1','p1','m4p','t'), ('p2','/w/2','p2','m4p','t');
UPDATE projects SET handed_off_to='elsewhere' WHERE id='p2';
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity) VALUES
 ('bold','p1','old','codex','t1','t','co1'), ('bnew','p1','new','codex','t2','t',NULL), ('bcl','p1','cl','claude','t3','t',NULL), ('bho','p2','ho','codex','t4','t',NULL);
INSERT INTO runs (id, bot_id, state, pane_id, started_at, runtime_identity) VALUES
 ('rold','bold','running','w1:p1','2026-09-15T03:00:00Z',NULL),
 ('rnew','bnew','running','w1:p2','2026-09-15T09:00:00Z','  '),
 ('rcl','bcl','running','w1:p3','2026-09-15T10:00:00Z',NULL),
 ('rho','bho','running','w2:p1','2026-09-15T10:00:00Z',NULL),
 ('rstop','bnew','stopped','w1:p4','2026-09-15T11:00:00Z',NULL);
`

func TestCodexPaneRunsListsLiveCodexPanesNewestFirst(t *testing.T) {
	_, conn := testdb.Fresh(t, codexSeed)
	got, err := CodexPaneRuns(context.Background(), conn, "m4p")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].RunID != "rnew" || got[1].RunID != "rold" {
		t.Fatalf("%+v", got)
	}
	if got[0].Identity != nil || got[1].Identity == nil || *got[1].Identity != "co1" || got[1].ScreenAt == nil || *got[1].ScreenAt != "2026-09-15T03:00:00Z" {
		t.Fatalf("%+v %+v", got[0], got[1])
	}
}

func TestCodexTurnHosts(t *testing.T) {
	_, conn := testdb.Fresh(t, codexSeed)
	for _, id := range []ports.BotID{"bnew", "bcl", "bho", ""} {
		bot := &id
		if id == "" {
			bot = nil
		}
		hosts, err := CodexTurnHosts(t.Context(), conn, bot)
		want := id == "bnew" || id == ""
		if err != nil || (want && (len(hosts) != 1 || hosts[0] != "m4p")) || (!want && len(hosts) != 0) {
			t.Fatalf("%q: %v %v", id, hosts, err)
		}
	}
}

func TestCodexTurnWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCodexFixture(t)
		d := f.d
		d.Now = time.Now
		d.Turns = eventbus.NewTurnBus()
		d.TurnHosts = func(_ context.Context, bot *ports.BotID) ([]string, error) {
			if bot == nil {
				return []string{"local", "m4p", "offline", "disabled"}, nil
			}
			if *bot == "overflow" {
				for range eventbus.Capacity + 1 {
					d.Turns.Send(eventbus.TurnEvent{})
				}
			}
			if *bot == "local-codex" {
				return []string{"local"}, nil
			}
			if *bot == "codex" {
				return []string{"m4p"}, nil
			}
			return nil, nil
		}
		d.KindDisabled = func(_ context.Context, h string) bool { return h == "disabled" }
		reads := make(chan string, 200)
		d.Runs = func(_ context.Context, h string) ([]CodexPaneRun, error) { reads <- h; return nil, nil }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan struct{})
		hosts := []string{"local"}
		go func() { defer close(stopped); d.Run(ctx, func(context.Context) []string { return hosts }) }()
		synctest.Wait()
		initial := len(f.rpcs)
		if initial == 0 || len(reads) != 1 {
			t.Fatal("missing startup round")
		}
		<-reads
		hosts = []string{"local", "m4p", "disabled"}
		send := func(id ports.BotID) { d.Turns.Send(eventbus.TurnEvent{BotID: id, Status: "completed"}) }
		advance := func(d time.Duration) { time.Sleep(d + time.Millisecond); synctest.Wait() }
		send("claude")
		d.Turns.Send(eventbus.TurnEvent{BotID: "codex", Status: "running"})
		advance(3 * time.Second)
		if len(reads) != 0 {
			t.Fatal(reads)
		}
		for range 50 {
			send("codex")
		}
		advance(time.Second)
		if len(reads) != 0 {
			t.Fatal(reads)
		}
		advance(time.Second)
		if len(reads) != 1 || <-reads != "m4p" || len(f.rpcs) != initial {
			t.Fatalf("%v %v", reads, f.rpcs)
		}
		send("overflow")
		advance(2 * time.Second)
		if len(reads) != 2 || <-reads != "local" || <-reads != "m4p" {
			t.Fatal(reads)
		}
		hosts = []string{"local"}
		for i := 8; i <= 300; i++ {
			send("local-codex")
			advance(time.Second)
			if len(reads) != (i-7)/2+i/60 || (i < 300 && len(f.rpcs) != initial) {
				t.Fatalf("%ds: %v %v", i, reads, f.rpcs)
			}
		}
		if len(f.rpcs) != 2*initial {
			t.Fatal(f.rpcs)
		}
		hosts = []string{"local", "m4p"}
		send("codex")
		synctest.Wait()
		cancel()
		<-stopped
		advance(time.Minute)
		if len(reads) != 146+5 {
			t.Fatal(reads)
		}
	})
}

func TestCodexTurnRepaint(t *testing.T) {
	for _, late := range []bool{false, true} {
		f := newCodexFixture(t)
		f.runs = []CodexPaneRun{{PaneID: "pane"}}
		f.screens["pane"] = codexScreen(90)
		f.d.RefreshFromPanes(t.Context(), qm.LocalHost)
		at := f.now.Format(time.RFC3339)
		f.runs[0].ScreenAt = &at
		f.now = f.now.Add(2 * time.Second)
		want := float64(10)
		if !late {
			f.screens["pane"] = codexScreen(80)
			want = 20
		}
		f.d.RefreshFromPanes(t.Context(), qm.LocalHost)
		if got := codexFiveUsed(t, f); got != want {
			t.Fatalf("late=%t: got %v", late, got)
		}
		f.screens["pane"] = codexScreen(80)
		f.now = f.now.Add(58 * time.Second)
		f.d.PollOnce(t.Context(), []string{qm.LocalHost}, false)
		if got := codexFiveUsed(t, f); got != 20 {
			t.Fatalf("late=%t: regular got %v", late, got)
		}
	}
}
