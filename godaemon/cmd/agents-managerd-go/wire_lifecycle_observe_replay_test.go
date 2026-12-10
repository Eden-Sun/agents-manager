package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const rpToken = "/shadow-rec"

var rpRoots = []string{"home/.claude/projects/-shadow", "home/.codex/sessions/2026/12/10", "home/.gemini/antigravity-cli/brain/5e69519d-3333-496d-aa7a-000000000003"}

type rpStep struct {
	BeforeHook int    `json:"before_hook"`
	Path       string `json:"path"`
	Line       string `json:"line"`
}

type rpIdentities struct{ home string }

func (rpIdentities) ForHost(context.Context, string, string) *ports.IdentityInfo { return nil }
func (r rpIdentities) LocalHome() string                                         { return r.home }

type rpDriver struct {
	t       *testing.T
	root    string
	steps   []rpStep
	seen    int
	hooks   int
	c       *core
	inbox   hookinbox.Inbox
	lastSeq ports.EventSeq
	restore func()
	live    string
	errs    []string
}

func (d *rpDriver) init(env *shadow.Env) error {
	if d.c != nil {
		return nil
	}
	d.restore = db.SetNowFunc(env.Clock.Now)
	other, _ := testdb.Fresh(d.t, "")
	c, err := buildCore(options{dataDir: other, shadowDB: env.DBPath, mode: ports.ModeReplay, port: 7791, exe: "/x/agents-managerd-go", state: appstate.New("")})
	if err != nil {
		return err
	}
	d.c = c
	d.t.Cleanup(func() { c.state.Stop(); c.conn.Close() })
	c.rt.Clock = env.Clock
	c.rt.HerdrPort = env.Herdr
	c.rt.PaneProbe = portstest.NewFakePaneProbe()
	p := c.lcObs.peers
	p.mu.Lock()
	p.identities = rpIdentities{home: d.root + "/home"}
	p.mu.Unlock()
	if _, err := c.lcObs.hooks.runtime(); err != nil {
		return err
	}
	d.inbox = hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}
	d.lastSeq = c.bus.CurrentSeq()
	return nil
}

func (d *rpDriver) Close() error {
	if d.restore != nil {
		d.restore()
	}
	return nil
}

func (d *rpDriver) drain(ctx context.Context, env *shadow.Env) {
	evs, _ := d.c.bus.Backlog(d.lastSeq)
	for _, ev := range evs {
		if os.Getenv("RP_EMIT") != "" && (ev.Kind == "message_added" || ev.Kind == os.Getenv("RP_EMIT")) {
			d.t.Logf("EMIT %d %s", d.seen, ev.Data())
		}
		_, _ = env.Events.EmitPayload(ctx, ev.Kind, json.RawMessage(ev.Data()))
		d.lastSeq = ev.Seq
	}
}

func (d *rpDriver) writeTranscripts() error {
	for _, s := range d.steps {
		if s.BeforeHook != d.seen {
			continue
		}
		f, err := os.OpenFile(filepath.Join(d.root, s.Path), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(s.Line + "\n")
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	d.seen++
	return nil
}

func (d *rpDriver) Handle(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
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
		if err := d.c.lcObs.hooks.ProcessFor(ctx, got, &id); err != nil {
			d.errs = append(d.errs, strings.ReplaceAll(err.Error(), "\n", " | "))
		}
		if err := d.inbox.MarkDone(ctx, row.ID); err != nil {
			return false, err
		}
		d.hooks++
	}
	d.drain(ctx, env)
	return true, nil
}

func (d *rpDriver) receive(ctx context.Context, path string, body hookrecv.HookBody) (string, error) {
	auth := hookrecv.BotAuth{}
	var bot *db.Bot
	if err := d.c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, body.BotID)
		return err
	}); err != nil {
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
		guard, err := d.c.rt.BotLock.LockBot(ctx, ports.BotID(body.BotID))
		if err != nil {
			return "", err
		}
		defer guard.Unlock()
		if err := d.c.lcObs.hooks.ProcessLocked(ctx, guard, body); err != nil {
			d.errs = append(d.errs, "statusline: "+strings.ReplaceAll(err.Error(), "\n", " | "))
		}
		d.hooks++
		return `{}`, nil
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

func rpText(t *testing.T, fixture, name, root string) string {
	raw, err := os.ReadFile(filepath.Join(fixture, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), rpToken, root)
}

func rpDB(t *testing.T, seed, path string) {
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

func TestShadowReplayOfRecordedHooksThroughTheRealCore(t *testing.T) {
	fixture := "../../internal/lifecycle/hookproc/testdata/shadow/hooks"
	root := t.TempDir()
	for _, r := range rpRoots {
		if err := os.MkdirAll(filepath.Join(root, r), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	boot := filepath.Join(t.TempDir(), shadow.BootDirPrefix+"hooks")
	live := t.TempDir()
	if err := os.MkdirAll(boot, 0o700); err != nil {
		t.Fatal(err)
	}
	initRows := rpText(t, fixture, "init.sql", root)
	rpDB(t, initRows, filepath.Join(boot, shadow.InitDBFile))
	rpDB(t, rpText(t, fixture, "expected.sql", root), filepath.Join(boot, shadow.FinalDBFile))
	rpDB(t, initRows, db.Path(live))
	if err := os.WriteFile(filepath.Join(boot, shadow.TraceFile), []byte(rpText(t, fixture, "trace.jsonl", root)), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &rpDriver{t: t, root: root, live: live}
	for _, line := range strings.Split(strings.TrimSpace(rpText(t, fixture, "transcripts.jsonl", root)), "\n") {
		var s rpStep
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatal(err)
		}
		d.steps = append(d.steps, s)
	}
	noMask := false
	rep, err := shadow.Run(db.WithWriteTxBudget(context.Background(), 30*time.Second), shadow.WithLifecyclePreset(shadow.RunOptions{
		BundleDir: boot, LiveDataDir: live, Driver: d, Gate1Threshold: 0.05, MaskActualDB: &noMask,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if p := os.Getenv("RP_REPORT"); p != "" {
		out, _ := json.MarshalIndent(rep, "", "  ")
		_ = os.WriteFile(p, out, 0o600)
	}
	got := map[string]int{}
	for _, x := range rep.DB.Diffs {
		got["db/"+x.Table+"/"+x.Kind+"/"+x.Column]++
	}
	for _, x := range rep.WS.Diffs {
		k := x.ExpectedKind
		if k == "" {
			k = x.ActualKind
		}
		got["ws/"+k+"/"+x.Kind]++
	}
	for _, x := range rep.HTTP.Diffs {
		got["http/"+x.Path+"/"+x.Kind]++
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("diff %-60s %d", k, got[k])
	}
	for _, e := range d.errs {
		t.Logf("hook error: %s", e)
	}
	t.Logf("hooks=%d http=%d/%d db=%d/%d ws=%d/%d diff_rate=%.4f (%d/%d)", d.hooks, rep.HTTP.TotalCompared-rep.HTTP.Diff, rep.HTTP.TotalCompared,
		rep.DB.RowsCompared-rep.DB.RowsDiff, rep.DB.RowsCompared, rep.WS.TotalCompared-rep.WS.Diff, rep.WS.TotalCompared, rep.DiffRate, rep.DiffUnits, rep.TotalUnits)
	if len(d.errs) != 0 {
		t.Fatalf("every hook must be processed without an error, got %d: %v", len(d.errs), d.errs)
	}
	known := map[string]int{
		"ws/bot_status/missing_event":               30,
		"ws/turn_progress/missing_event":            4,
		"ws/message_added/missing_event":            1,
		"ws/turn_updated/missing_event":             1,
		"db/quota_cache/column_mismatch/quota_json": 1,
		"ws/quota_updated/extra_event":              1,
	}
	if !reflect.DeepEqual(got, known) {
		t.Fatalf("the real-core replay differs from the attributed list:\n got  %v\n want %v", got, known)
	}

}
