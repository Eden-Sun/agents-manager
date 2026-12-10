package hookproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const hookSlackMS = 500

var (
	noMask              = false
	bootOnlyTables      = []string{"supervisor_inbox", "supervisor_roles"}
	bootOnlyWSEvents    = []string{"supervisor_health"}
	sqlClockColumns     = []string{"runs.agent_status_since"}
	hookWriteTimestamps = []string{
		"hook_events.received_at", "hook_events.processed_at",
		"turns.created_at", "turns.completed_at", "turns.started_at", "turns.updated_at",
		"messages.created_at", "runs.transcript_baseline_at",
		"conversations.updated_at", "quota_cache.updated_at",
		"runs.status_json", "runs.subagent_json",
	}
)

type hookReplay struct {
	log     *calls
	locks   *portstest.FakeBotLock
	host    *fakeHost
	inbox   hookinbox.Inbox
	proc    *Processor
	hooks   int
	restore func()
}

type shadowHosts struct {
	*portstest.FakeHostRuntime
	host *fakeHost
}

func (h shadowHosts) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.host.RunIfCurrent(ctx, f, fn)
}

type stopStubs struct {
	stop.Queue
	stop.Runtime
	stop.TurnSupport
	stop.APIBots
}

func (stopStubs) CancelAPIErrorNudge(ports.BotID) {}

func (stopStubs) RevokeOrphanedQueuedTurns(context.Context, ports.BotID, string) []ports.TurnID {
	return nil
}

func (stopStubs) ClearAgyBusyForFailedTurn(context.Context, ports.TurnID) error { return nil }

func (stopStubs) ObserveIdle(ports.RunID, string) {}

type shadowHost struct {
	*fakeHost
	env *shadow.Env
}

func (h shadowHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	_, _ = h.env.Events.EmitPayload(ctx, eventbus.KindMessageAdded, map[string]any{"bot_id": bot, "message": messages.WireMessage(m)})
}

func (h shadowHost) EmitTurn(ctx context.Context, id ports.TurnID) {
	var turn *db.Turn
	var bot string
	if err := h.env.Core.Read(func(q db.CoreConn) (err error) {
		turn, bot, err = db.TurnWithOwner(ctx, q, id)
		return err
	}); err != nil || turn == nil {
		return
	}
	_, _ = h.env.Events.EmitPayload(ctx, eventbus.KindTurnUpdated, map[string]any{"bot_id": bot, "turn": messages.WireTurn(*turn)})
}

func (d *hookReplay) Close() error {
	if d.restore != nil {
		d.restore()
	}
	return nil
}

func (d *hookReplay) init(env *shadow.Env) error {
	if d.proc != nil {
		return nil
	}
	d.restore = db.SetNowFunc(env.Clock.Now)
	d.log = &calls{}
	d.locks = portstest.NewFakeBotLock()
	d.host = &fakeHost{calls: d.log}
	host := shadowHost{fakeHost: d.host, env: env}
	ints, err := stop.New(stop.Deps{
		Store: env.Core, Locks: d.locks, Herdr: env.Herdr, Hosts: shadowHosts{portstest.NewFakeHostRuntime(portstest.NewCallLog()), d.host},
		Clock: env.Clock, Tasks: &portstest.FakeBgTasks{}, FS: localfs.New(), Transcripts: portstest.NewFakeTranscriptAccess(),
		Events: host, Status: env.Events, Watches: messages.NewPaneWatches(), Queue: stopStubs{}, Runtime: stopStubs{},
		Turns: stopStubs{}, API: stopStubs{},
	})
	if err != nil {
		return err
	}
	d.inbox = hookinbox.Inbox{DB: env.Core, Clock: env.Clock}
	d.proc = New(Deps{
		DB: env.Core, Clock: env.Clock, Files: localfs.New(), Locks: d.locks, Sink: env.Events,
		Host: host, Interrupts: ints, TurnClose: fakeTurnClose{d.log},
		Compacting: compacting.New(), Paused: sessionpaused.New(), AgyBusy: agybusy.New(env.Core, env.Clock, nil),
		Relays: agentrelay.New(env.Clock), CacheClock: cacheclock.New(noWindows{}, env.Clock),
		AgyCompactions: statusline.NewCompactions(), Sessions: oneSession{},
	})
	return nil
}

func (d *hookReplay) Handle(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
	if entry.Kind != "http" {
		return false, nil
	}
	h, err := entry.AsHTTP()
	if err != nil || !strings.HasPrefix(h.Path, "/hook/") {
		return false, err
	}
	if err := d.init(env); err != nil {
		return false, err
	}
	body, err := hookrecv.DecodeHookBody(string(h.ReqBody))
	if err != nil {
		return false, err
	}
	res, err := d.receive(ctx, h.Path, body)
	if err != nil {
		return false, err
	}
	env.RecordHTTP(shadow.CapturedHTTP{
		Seq: entry.Seq, TSMs: entry.TSMs, Window: env.CurrentWindow(), Method: h.Method, Path: h.Path,
		RouteOwnedByGo: true, RouteGroup: "hook", RoutePattern: "/hook/{provider}",
		ExpectedStatus: h.Status, ActualStatus: 200, ExpectedBody: h.ResBody, ActualBody: []byte(res),
	})
	rows, err := d.inbox.Pending(ctx, "9999-12-31T00:00:00.000Z", 64)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		got, err := hookrecv.DecodeHookBody(row.BodyJSON)
		if err != nil {
			return false, err
		}
		id := row.ID
		if err := d.proc.ProcessFor(ctx, got, &id); err != nil {
			return false, err
		}
		if err := d.inbox.MarkDone(ctx, row.ID); err != nil {
			return false, err
		}
		d.hooks++
	}
	return true, nil
}

func (d *hookReplay) receive(ctx context.Context, path string, body hookrecv.HookBody) (string, error) {
	auth := hookrecv.BotAuth{}
	bot, err := d.proc.bot(ctx, body.BotID)
	if err != nil {
		return "", err
	}
	if bot != nil {
		auth = hookrecv.BotAuth{Found: true, Kind: bot.Kind, Token: bot.HookToken, Deleted: bot.DeletedAt != nil}
	}
	adm := hookrecv.AdmitHook(auth, auth.Token, strings.TrimPrefix(path, "/hook/"), body)
	if body.Provider == "" {
		body.Provider = strings.TrimPrefix(path, "/hook/")
	}
	body.Provider = strings.ToLower(body.Provider)
	switch adm.Route {
	case hookrecv.RouteReject:
		return `{"error":"` + adm.Error + `"}`, nil
	case hookrecv.RouteStatusLine:
		guard, err := d.locks.LockBot(ctx, ports.BotID(body.BotID))
		if err != nil {
			return "", err
		}
		defer guard.Unlock()
		return `{}`, d.proc.ProcessLocked(ctx, guard, body)
	case hookrecv.RouteStore:
	}
	accepted, err := d.inbox.Accept(ctx, body, hookinbox.SourceHTTP)
	if err != nil {
		return "", err
	}
	if accepted == hookinbox.Stored {
		return `{"stored":true}`, nil
	}
	return `{"stored":false}`, nil
}

func shadowDB(t *testing.T, rows, path string) {
	t.Helper()
	seed, err := os.ReadFile(rows)
	if err != nil {
		t.Fatal(err)
	}
	live, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+string(seed))
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
}

func hookBundle(t *testing.T, fixture string) (bundle, live string) {
	t.Helper()
	dir := t.TempDir()
	boot := filepath.Join(dir, shadow.BootDirPrefix+"hooks")
	live = t.TempDir()
	if err := os.MkdirAll(boot, 0o700); err != nil {
		t.Fatal(err)
	}
	shadowDB(t, filepath.Join(fixture, "init.sql"), filepath.Join(boot, shadow.InitDBFile))
	shadowDB(t, filepath.Join(fixture, "expected.sql"), filepath.Join(boot, shadow.FinalDBFile))
	shadowDB(t, filepath.Join(fixture, "init.sql"), db.Path(live))
	trace, err := os.ReadFile(filepath.Join(fixture, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boot, shadow.TraceFile), trace, 0o600); err != nil {
		t.Fatal(err)
	}
	return boot, live
}

var attributedHookDiffs = map[string]int{
	"ws/bot_status/missing_event":    31,
	"ws/turn_progress/missing_event": 4,
	"db/quota_cache/missing_row/":    1,
}

func residualDiffs(rep shadow.Report) map[string]int {
	out := map[string]int{}
	for _, d := range rep.DB.Diffs {
		out["db/"+d.Table+"/"+d.Kind+"/"+d.Column]++
	}
	for _, d := range rep.WS.Diffs {
		kind := d.ExpectedKind
		if kind == "" {
			kind = d.ActualKind
		}
		out["ws/"+kind+"/"+d.Kind]++
	}
	for _, d := range rep.HTTP.Diffs {
		out["http/"+d.Path+"/"+d.Kind]++
	}
	for _, d := range rep.Herdr.Diffs {
		out["herdr/"+d.Kind]++
	}
	return out
}

func replayHooks(t *testing.T, fixture string) (shadow.Report, *hookReplay) {
	t.Helper()
	bundle, live := hookBundle(t, fixture)
	d := &hookReplay{}
	rep, err := shadow.Run(db.WithWriteTxBudget(context.Background(), 30*time.Second), shadow.RunOptions{
		BundleDir: bundle, LiveDataDir: live, Driver: d, Gate1Threshold: 0.05,
		MaskActualDB: &noMask, IgnoreDBTables: bootOnlyTables, IgnoreDBColumns: sqlClockColumns,
		BackgroundWSEvents: append(append([]string(nil), shadow.DefaultBackgroundWSEvents...), bootOnlyWSEvents...),
		RemapULIDRefs:      true, TimestampSlackMS: hookSlackMS,
		WriteTimestampWhitelist: append(append([]string(nil), shadow.DefaultWriteTimestampFields...), hookWriteTimestamps...),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p := os.Getenv("AM_SHADOW_REPORT"); p != "" {
		out, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(p, out, 0o600); err != nil {
			t.Log(err)
		}
	}
	return rep, d
}

func TestShadowReplayOfRecordedHooks(t *testing.T) {
	rep, d := replayHooks(t, filepath.Join("testdata", "shadow", "hooks"))
	if d.hooks != 31 || rep.HTTP.TotalCompared != 33 || rep.HTTP.Diff != 0 {
		t.Fatalf("replayed %d hooks, http compared=%d diff=%d; want 31 hooks over 33 requests with no http diff", d.hooks, rep.HTTP.TotalCompared, rep.HTTP.Diff)
	}
	got := residualDiffs(rep)
	attributed := 0
	for k, n := range got {
		if attributedHookDiffs[k] != n {
			t.Errorf("residual diff %s: got %d, attributed %d", k, n, attributedHookDiffs[k])
		}
		attributed += min(n, attributedHookDiffs[k])
	}
	for k, n := range attributedHookDiffs {
		if _, ok := got[k]; !ok {
			t.Errorf("attributed diff %s (%d) no longer appears; shrink the list", k, n)
		}
	}
	core := float64(rep.DiffUnits-attributed) / float64(rep.TotalUnits)
	t.Logf("hooks=%d diff_rate=%.4f (%d/%d) core_diff_rate=%.4f", d.hooks, rep.DiffRate, rep.DiffUnits, rep.TotalUnits, core)
	if core > rep.Gate1Threshold {
		t.Fatalf("diff rate outside the attributed differences is %.4f, above gate 1 (%.2f)", core, rep.Gate1Threshold)
	}
}
