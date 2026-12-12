package hookproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const shadowRootToken = "/shadow-rec"

var (
	transcriptRoots = []string{"home/.claude/projects/-shadow", "home/.codex/sessions/2026/12/10", "home/.gemini/antigravity-cli/brain/5e69519d-3333-496d-aa7a-000000000003"}
	noMask          = false
)

type hookReplay struct {
	log     *calls
	locks   *portstest.FakeBotLock
	host    *fakeHost
	inbox   hookinbox.Inbox
	proc    *Processor
	hooks   int
	restore func()
	root    string
	steps   []transcriptStep
	seen    int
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

type shadowTurns struct {
	stopStubs
	host shadowHost
}

func (t shadowTurns) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return t.host.LocalTranscriptAllowed(ctx, bot, path)
}

type shadowHost struct {
	*fakeHost
	env   *shadow.Env
	root  string
	files ports.LocalFS
}

type shadowRoots struct {
	kind string
	home string
}

func (r shadowRoots) Kind() string                         { return r.kind }
func (r shadowRoots) IsLocal(context.Context) (bool, bool) { return true, true }
func (r shadowRoots) ClaudeConfigDir(context.Context) (string, bool) {
	return r.home + "/.claude", true
}
func (r shadowRoots) CodexHome(context.Context) (string, bool) { return r.home + "/.codex", true }
func (r shadowRoots) AgyHome(context.Context) (string, bool)   { return r.home, true }

func (h shadowHost) roots(bot db.Bot) shadowRoots {
	return shadowRoots{kind: bot.Kind, home: h.root + "/home"}
}

func (h shadowHost) TranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return transcriptread.AllowedFor(ctx, h.files, h.roots(bot), path)
}

func (h shadowHost) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return transcriptread.LocalAllowedFor(ctx, h.files, h.roots(bot), path)
}

func (h shadowHost) LocalCodexHome(_ context.Context, bot db.Bot) (string, bool) {
	return h.roots(bot).home + "/.codex", true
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
	host := shadowHost{fakeHost: d.host, env: env, root: d.root, files: localfs.New()}
	ints, err := stop.New(stop.Deps{
		Store: env.Core, Locks: d.locks, Herdr: env.Herdr, Hosts: shadowHosts{portstest.NewFakeHostRuntime(portstest.NewCallLog()), d.host},
		Clock: env.Clock, Tasks: &portstest.FakeBgTasks{}, FS: localfs.New(), Transcripts: portstest.NewFakeTranscriptAccess(),
		Events: host, Status: env.Events, Watches: messages.NewPaneWatches(), Queue: stopStubs{}, Runtime: stopStubs{},
		Turns: shadowTurns{host: host}, API: stopStubs{},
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
	if entry.Kind == "herdr_event" {
		if err := d.init(env); err != nil {
			return false, err
		}
		return d.paneStatus(ctx, env, entry)
	}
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
	if err := d.writeTranscripts(); err != nil {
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

func (d *hookReplay) paneStatus(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
	ev, err := entry.AsHerdrEvent()
	if err != nil || ev.Event != "pane.agent_status_changed" {
		return false, err
	}
	var data struct {
		Pane   string `json:"pane_id"`
		Status string `json:"agent_status"`
	}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		return false, err
	}
	var opened *string
	var bot string
	err = env.Core.Write(ctx, func(q db.CoreConn) error {
		runID, found, err := scalar[string](ctx, q, "SELECT id FROM runs WHERE pane_id = ? AND state = 'running'", data.Pane)
		if err != nil || !found {
			return err
		}
		run, err := db.Fetch[db.Run](ctx, q, runID)
		if err != nil || run == nil || run.AgentStatus == data.Status {
			return err
		}
		if _, err := q.ExecContext(ctx, "UPDATE runs SET agent_status = ? WHERE id = ?", data.Status, run.ID); err != nil {
			return err
		}
		if data.Status != "working" {
			return nil
		}
		active, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil || active != nil {
			return err
		}
		conv, found, err := scalar[string](ctx, q, "SELECT id FROM conversations WHERE bot_id = ?", run.BotID)
		if err != nil || !found {
			return err
		}
		id := db.NewULID()
		if err := turnclose.InsertExternalTurn(ctx, q, id, conv, run.ID, nil); err != nil {
			return err
		}
		opened, bot = &id, run.BotID
		return nil
	})
	if err != nil {
		return false, err
	}
	if opened != nil {
		d.log.add("BeginExternalTurn %s", bot)
		shadowHost{fakeHost: d.host, env: env}.EmitTurn(ctx, ports.TurnID(*opened))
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

func shadowDB(t *testing.T, seed, path string) {
	t.Helper()
	live, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+seed)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
}

type transcriptStep struct {
	BeforeHook int    `json:"before_hook"`
	Path       string `json:"path"`
	Line       string `json:"line"`
}

func fixtureText(t *testing.T, fixture, name, root string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), shadowRootToken, root)
}

func hookBundle(t *testing.T, fixture string) (bundle, live string, d *hookReplay) {
	t.Helper()
	root := t.TempDir()
	for _, dir := range transcriptRoots {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	boot := filepath.Join(t.TempDir(), shadow.BootDirPrefix+"hooks")
	live = t.TempDir()
	if err := os.MkdirAll(boot, 0o700); err != nil {
		t.Fatal(err)
	}
	initRows := fixtureText(t, fixture, "init.sql", root)
	shadowDB(t, initRows, filepath.Join(boot, shadow.InitDBFile))
	shadowDB(t, fixtureText(t, fixture, "expected.sql", root), filepath.Join(boot, shadow.FinalDBFile))
	shadowDB(t, initRows, db.Path(live))
	if err := os.WriteFile(filepath.Join(boot, shadow.TraceFile), []byte(fixtureText(t, fixture, "trace.jsonl", root)), 0o600); err != nil {
		t.Fatal(err)
	}
	d = &hookReplay{root: root}
	for _, line := range strings.Split(strings.TrimSpace(fixtureText(t, fixture, "transcripts.jsonl", root)), "\n") {
		var step transcriptStep
		if err := json.Unmarshal([]byte(line), &step); err != nil {
			t.Fatal(err)
		}
		d.steps = append(d.steps, step)
	}
	return boot, live, d
}

func (d *hookReplay) writeTranscripts() error {
	for _, step := range d.steps {
		if step.BeforeHook != d.seen {
			continue
		}
		f, err := os.OpenFile(filepath.Join(d.root, step.Path), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(step.Line + "\n")
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	d.seen++
	return nil
}

var goOnlyWSFields = []string{"turn.queue_class"}

var attributedHookDiffs = map[string]int{
	"ws/bot_status/missing_event":    46,
	"ws/turn_progress/missing_event": 5,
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
	bundle, live, d := hookBundle(t, fixture)
	rep, err := shadow.Run(db.WithWriteTxBudget(context.Background(), 30*time.Second), shadow.WithLifecyclePreset(shadow.RunOptions{
		BundleDir: bundle, LiveDataDir: live, Driver: d, Gate1Threshold: 0.05,
		MaskActualDB:   &noMask,
		IgnoreWSFields: goOnlyWSFields,
	}))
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
	if d.hooks != 34 || rep.HTTP.TotalCompared != 36 || rep.HTTP.Diff != 0 {
		t.Fatalf("replayed %d hooks, http compared=%d diff=%d; want 34 hooks over 36 requests with no http diff", d.hooks, rep.HTTP.TotalCompared, rep.HTTP.Diff)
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

func TestShadowGoOnlyFieldIsExact(t *testing.T) {
	recorded := json.RawMessage(`{"turn":{"id":"t1","status":"completed"}}`)
	expected := []shadow.WSOutEntry{{EventKind: "turn_updated", Data: recorded}}
	cases := []struct {
		name      string
		actual    string
		wantMatch bool
	}{
		{"known go-only field is dropped", `{"turn":{"id":"t1","status":"completed","queue_class":"user"}}`, true},
		{"same field at another depth still fails", `{"turn":{"id":"t1","status":"completed"},"queue_class":"user"}`, false},
		{"unknown extra field still fails", `{"turn":{"id":"t1","status":"completed","queue_class_v2":"user"}}`, false},
	}
	for _, tc := range cases {
		rep := shadow.DiffWSEvents(expected, []shadow.CapturedWSEvent{{EventKind: "turn_updated", Data: json.RawMessage(tc.actual)}},
			shadow.DiffOptions{IgnoreWSFields: goOnlyWSFields})
		if (rep.Diff == 0) != tc.wantMatch {
			t.Errorf("%s: diff=%d matched=%d, want match=%v (report %+v)", tc.name, rep.Diff, rep.Matched, tc.wantMatch, rep.Diffs)
		}
	}
}
