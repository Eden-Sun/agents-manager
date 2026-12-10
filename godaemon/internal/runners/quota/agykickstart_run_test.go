package quota

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	kickHost     = "mac_builder"
	kickOld      = "2026-12-05T10:00:00.000Z"
	kickFresh    = "2026-12-12T10:00:00.000Z"
	kickIdentity = "ag0"
	kickAgyBot   = "ag1"
)

var kickSeed = botSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('ag1','p1','ag1','agy','h9','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c9','ag1','t');
`

const kickHeldTurn = `INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold) VALUES ('t9','c9','web','queued','pending','派工','t','{"identity":"ag0"}');`

type scriptedProbe struct {
	rows []KeyedQuota
	err  error
}

type fakeKickTools struct {
	exe       string
	ids       []qm.IdentityCfg
	loggedOut map[string]bool
}

func (f *fakeKickTools) CachedPath(context.Context, string, string) (string, bool) {
	return f.exe, f.exe != ""
}

func (f *fakeKickTools) Identities(context.Context, string) []qm.IdentityCfg { return f.ids }

func (f *fakeKickTools) LoggedOut(_, identity string) bool { return f.loggedOut[identity] }

type fakeKickProbes struct {
	script     []scriptedProbe
	probeCalls int
	paneKicks  int
	localKicks int
	kickErr    error
}

func (f *fakeKickProbes) IdentityProbe(context.Context, string, ports.HostFence, string, string, qm.IdentityCfg) ([]KeyedQuota, error) {
	f.probeCalls++
	if len(f.script) == 0 {
		return nil, errors.New("no scripted probe left")
	}
	next := f.script[0]
	f.script = f.script[1:]
	return next.rows, next.err
}

func (f *fakeKickProbes) LocalKick(context.Context, string, map[string]string, *string) error {
	f.localKicks++
	return f.kickErr
}

func (f *fakeKickProbes) PaneKick(context.Context, string, ports.HostFence, string, map[string]string, *string) error {
	f.paneKicks++
	return f.kickErr
}

type fakeKickQuotas struct {
	m      map[string]qm.Quota
	stored []string
}

func (f *fakeKickQuotas) Get(key string) (qm.Quota, bool) {
	q, ok := f.m[key]
	return q, ok
}

func (f *fakeKickQuotas) SetFenced(host, base string, _ qm.Quota, fence *qm.Fence) error {
	f.stored = append(f.stored, host+"/"+base+"@"+fmt.Sprint(fence.Generation))
	return nil
}

type fakeKickNotify struct {
	events  []map[string]any
	pushes  []string
	flushed []string
}

func (f *fakeKickNotify) Emit(_ context.Context, data map[string]any) {
	f.events = append(f.events, data)
}

func (f *fakeKickNotify) Push(_ context.Context, title, body, tag string) {
	f.pushes = append(f.pushes, title+"|"+body+"|"+tag)
}

func (f *fakeKickNotify) FlushQueued(botID string) { f.flushed = append(f.flushed, botID) }

type fakeKickModels map[string]map[string]any

func (f fakeKickModels) Get(key string) (map[string]any, bool) {
	v, ok := f[key]
	return v, ok
}

type noLock struct{}

func (noLock) Lock(string) func() { return func() {} }

type failingPrefs struct {
	*db.CoreStore
}

func (f failingPrefs) Read(fn func(db.CoreConn) error) error {
	return f.CoreStore.Read(func(q db.CoreConn) error { return fn(failingConn{CoreConn: q, failOn: "identity_prefs"}) })
}

type kickHarness struct {
	t      *testing.T
	store  *db.CoreStore
	k      *AgyKickstart
	tools  *fakeKickTools
	probes *fakeKickProbes
	quotas *fakeKickQuotas
	notify *fakeKickNotify
	key    string
	base   string
	ident  qm.IdentityCfg
}

func kickKeyFor() (string, string, qm.IdentityCfg) {
	ident := qm.IdentityCfg{Name: kickIdentity, Kind: kickKind, Env: map[string]string{}}
	name := kickIdentity
	base := qm.QuotaBaseDefaultAware(kickKind, &name, qm.IdentitySharesDefault(kickKind, ident.Env))
	return qm.QuotaKey(kickHost, base), base, ident
}

func kickRows(key, reset string) []KeyedQuota {
	return []KeyedQuota{{Key: key, Quota: qm.Quota{SevenDay: &qm.Window{ResetsAt: sp(reset)}}}}
}

func newKickHarness(t *testing.T, seed string, script ...scriptedProbe) *kickHarness {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	key, base, ident := kickKeyFor()
	h := &kickHarness{
		t: t, store: store, key: key, base: base, ident: ident,
		tools:  &fakeKickTools{exe: "/usr/bin/agy", ids: []qm.IdentityCfg{ident}, loggedOut: map[string]bool{}},
		probes: &fakeKickProbes{script: script},
		quotas: &fakeKickQuotas{m: map[string]qm.Quota{key: {SevenDay: &qm.Window{ResetsAt: sp(kickOld)}}}},
		notify: &fakeKickNotify{},
	}
	now, err := time.Parse(time.RFC3339, "2026-12-05T10:00:16Z")
	if err != nil {
		t.Fatal(err)
	}
	clock := portstest.NewFakeClock(ports.UnixMillis(now.UnixMilli()))
	h.k = &AgyKickstart{
		DB:     store,
		Fences: &fakeFences{current: true},
		Tools:  h.tools,
		Probes: h.probes,
		Quotas: h.quotas,
		Notify: h.notify,
		Models: fakeKickModels{},
		Locks:  noLock{},
		Ids:    identitiesStub{},
		Clock:  clock,
	}
	return h
}

func (h *kickHarness) row() *KickRow {
	h.t.Helper()
	r, err := h.k.loadRow(context.Background(), h.key, kickOld)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func freshProbe() scriptedProbe {
	key, _, _ := kickKeyFor()
	return scriptedProbe{rows: kickRows(key, kickFresh)}
}

func oldProbe() scriptedProbe {
	key, _, _ := kickKeyFor()
	return scriptedProbe{rows: kickRows(key, kickOld)}
}

func TestAKickedResetRecordsDoneAndAnnouncesTheNextWindow(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed)
	h.probes.script = []scriptedProbe{freshProbe(), freshProbe()}
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.probeCalls != 2 || h.probes.paneKicks != 1 {
		t.Fatalf("probes = %d, pane kicks = %d; want 2 probes around one kick", h.probes.probeCalls, h.probes.paneKicks)
	}
	if r := h.row(); r == nil || r.State != "done" {
		t.Fatalf("row = %+v, want done", r)
	}
	if len(h.notify.events) != 1 || h.notify.events[0]["mode"] != "kicked" || h.notify.events[0]["next_reset"] != kickFresh {
		t.Fatalf("events = %v, want one kicked event with next_reset", h.notify.events)
	}
	want := "AGY（ag0@mac_builder）7d 額度已重置，已自動開始使用（下次重置 12/12 18:00 (+8)）"
	if len(h.notify.pushes) != 1 || !strings.Contains(h.notify.pushes[0], want) {
		t.Fatalf("pushes = %v, want the kicked announcement", h.notify.pushes)
	}
}

func TestHeldPromptsAreReleasedInsteadOfKicking(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed+kickHeldTurn)
	h.probes.script = []scriptedProbe{freshProbe()}
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.paneKicks != 0 || h.probes.localKicks != 0 {
		t.Fatalf("kicks = %d/%d; held prompts must release, not send a request", h.probes.paneKicks, h.probes.localKicks)
	}
	if len(h.notify.flushed) != 1 || h.notify.flushed[0] != kickAgyBot {
		t.Fatalf("flushed = %v, want the held bot", h.notify.flushed)
	}
	if len(h.notify.events) != 1 || h.notify.events[0]["mode"] != "released" {
		t.Fatalf("events = %v, want one released event", h.notify.events)
	}
}

func TestAnAuthFailureFailsTheRunOnTheFirstAttemptAndAnnounces(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed, scriptedProbe{err: ProbeFail{Auth: true}})
	h.k.TickHost(context.Background(), kickHost)

	if r := h.row(); r == nil || r.State != "failed" || r.Attempts != 1 {
		t.Fatalf("row = %+v, want failed on attempt 1", r)
	}
	if h.probes.paneKicks != 0 {
		t.Fatal("auth failure must not kick")
	}
	if len(h.notify.events) != 1 || h.notify.events[0]["mode"] != "failed" || !strings.Contains(h.notify.pushes[0], "自動開窗失敗：agy 未登入，需要重新登入") {
		t.Fatalf("events = %v, pushes = %v; want the failed announcement", h.notify.events, h.notify.pushes)
	}
}

func TestANotResetProbeStaysPendingUntilTheLastAttempt(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed, oldProbe())
	h.k.TickHost(context.Background(), kickHost)

	if r := h.row(); r == nil || r.State != "pending" {
		t.Fatalf("row = %+v, want pending after the first unchanged reset", r)
	}
	if h.probes.paneKicks != 0 || len(h.notify.events) != 0 {
		t.Fatalf("pane kicks = %d, events = %v; a pending miss announces nothing", h.probes.paneKicks, h.notify.events)
	}
}

func TestTheLastAttemptThatStillSeesNoResetFailsAndAnnounces(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed, oldProbe())
	ctx := context.Background()
	key := h.key
	if err := h.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO agy_kickstarts (quota_key, resets_at, state, attempts, last_error, updated_at) VALUES (?, ?, 'pending', 2, NULL, '2026-12-05T09:00:00.000Z')`, key, kickOld)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.k.TickHost(ctx, kickHost)

	if r := h.row(); r == nil || r.State != "failed" || r.Attempts != 3 {
		t.Fatalf("row = %+v, want failed on attempt 3", r)
	}
	if len(h.notify.pushes) != 1 || !strings.Contains(h.notify.pushes[0], "重刷後的 7d 重置時間沒有變") {
		t.Fatalf("pushes = %v, want the failed announcement with the reason", h.notify.pushes)
	}
}

func TestADisabledIdentityNeverProbesOrKicks(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed+`INSERT INTO identity_prefs (host, kind, identity, disabled, agy_kickstart_disabled, updated_at) VALUES ('mac_builder','agy','ag0',0,1,'t');`)
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.probeCalls != 0 || h.probes.paneKicks != 0 || h.row() != nil {
		t.Fatalf("probes = %d, kicks = %d; a kick-disabled identity must do nothing", h.probes.probeCalls, h.probes.paneKicks)
	}
}

func TestUnreadablePrefsSkipTheHostInsteadOfKickingDisabledIdentities(t *testing.T) {
	h := newKickHarness(t, kickSeed)
	logs := captureWarn(t)
	h.k.DB = failingPrefs{h.store}
	h.probes.script = []scriptedProbe{freshProbe()}
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.probeCalls != 0 {
		t.Fatalf("probes = %d; with unreadable prefs nothing may be probed or kicked", h.probes.probeCalls)
	}
	if !strings.Contains(logs.String(), "identity prefs") {
		t.Fatalf("log = %q, want the skipped host warned", logs.String())
	}
}

func TestALoggedOutIdentityClearsItsArmedMark(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed)
	h.tools.loggedOut[kickIdentity] = true
	h.k.armedSet(h.key, Mark{Raw: kickOld, At: time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)})
	h.k.TickHost(context.Background(), kickHost)

	if _, ok := h.k.armedGet(h.key); ok {
		t.Fatal("logged-out identity: armed mark must be cleared")
	}
	if h.probes.probeCalls != 0 {
		t.Fatal("logged-out identity must not be probed")
	}
}

func kickHarnessWithIdentity(t *testing.T, seed string, ident qm.IdentityCfg, script ...scriptedProbe) (*kickHarness, string) {
	t.Helper()
	h := newKickHarness(t, seed, script...)
	name := ident.Name
	base := qm.QuotaBaseDefaultAware(kickKind, &name, qm.IdentitySharesDefault(kickKind, ident.Env))
	key := qm.QuotaKey(kickHost, base)
	h.key, h.base, h.ident = key, base, ident
	h.tools.ids = []qm.IdentityCfg{ident}
	h.quotas.m = map[string]qm.Quota{key: {SevenDay: &qm.Window{ResetsAt: sp(kickOld)}}}
	return h, key
}

func TestAnIdentityDisabledInItsOwnPrefsNeverProbesOrKicks(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed+`INSERT INTO identity_prefs (host, kind, identity, disabled, agy_kickstart_disabled, updated_at) VALUES ('mac_builder','agy','ag0',1,0,'t');`, freshProbe())
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.probeCalls != 0 || h.probes.paneKicks != 0 || h.row() != nil {
		t.Fatalf("probes = %d, kicks = %d; an identity disabled in its own prefs must do nothing", h.probes.probeCalls, h.probes.paneKicks)
	}
}

func TestTheDefaultAccountDisabledStopsAnIdentityThatSharesIt(t *testing.T) {
	t.Parallel()
	seed := kickSeed + `INSERT INTO identity_prefs (host, kind, identity, disabled, agy_kickstart_disabled, updated_at) VALUES ('mac_builder','agy','@default',1,0,'t');`

	shared := qm.IdentityCfg{Name: kickIdentity, Kind: kickKind, Env: map[string]string{}}
	h, _ := kickHarnessWithIdentity(t, seed, shared, freshProbe())
	h.k.TickHost(context.Background(), kickHost)
	if h.probes.probeCalls != 0 || h.probes.paneKicks != 0 {
		t.Fatalf("shared identity with @default disabled: probes = %d, kicks = %d; want none", h.probes.probeCalls, h.probes.paneKicks)
	}

	own := qm.IdentityCfg{Name: kickIdentity, Kind: kickKind, Env: map[string]string{"HOME": "/x/ag0"}}
	h2, _ := kickHarnessWithIdentity(t, seed, own, freshProbe(), freshProbe())
	h2.k.TickHost(context.Background(), kickHost)
	if h2.probes.probeCalls != 2 || h2.probes.paneKicks != 1 {
		t.Fatalf("own-dir identity with @default disabled: probes = %d, kicks = %d; want it to run (it does not share @default)", h2.probes.probeCalls, h2.probes.paneKicks)
	}
}

func TestAKindDisabledStopsTheWholeHost(t *testing.T) {
	t.Parallel()
	h := newKickHarness(t, kickSeed+`INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('mac_builder','agy',1,'t');`, freshProbe())
	h.k.TickHost(context.Background(), kickHost)

	if h.probes.probeCalls != 0 || h.probes.paneKicks != 0 || h.row() != nil {
		t.Fatalf("probes = %d, kicks = %d; a kind disabled on the host must do nothing", h.probes.probeCalls, h.probes.paneKicks)
	}
}

type kickIds struct{}

func (kickIds) IdentityForHost(_, name string) (qm.IdentityCfg, bool) {
	if name == kickIdentity {
		return qm.IdentityCfg{Name: name, Kind: kickKind, Env: map[string]string{"HOME": "/x/ag0"}}, true
	}
	return qm.IdentityCfg{}, false
}

func (kickIds) HostToolsDetected(string) bool { return true }

func TestHeldBotsAreOnlyReleasedForTheSameHostAndQuotaKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := qm.IdentityCfg{Name: kickIdentity, Kind: kickKind, Env: map[string]string{"HOME": "/x/ag0"}}

	h, _ := kickHarnessWithIdentity(t, kickSeed+kickHeldTurn, own)
	h.k.Ids = kickIds{}
	if got := h.k.heldBots(ctx, kickHost, h.base); len(got) != 1 || got[0] != kickAgyBot {
		t.Fatalf("same host and key: held = %v, want [%s]", got, kickAgyBot)
	}
	if got := h.k.heldBots(ctx, "other_host", h.base); len(got) != 0 {
		t.Fatalf("other host: held = %v, want none (the bot runs on mac_builder)", got)
	}

	other, _ := kickHarnessWithIdentity(t, kickSeed+`INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold) VALUES ('t9','c9','web','queued','pending','派工','t','{"identity":"ag9"}');`, own)
	other.k.Ids = kickIds{}
	if got := other.k.heldBots(ctx, kickHost, other.base); len(got) != 0 {
		t.Fatalf("held for another identity: held = %v, want none for the ag0 key", got)
	}
}

func TestTickPrunesRowsOlderThanThirtyDays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newKickHarness(t, kickSeed)
	if err := h.store.Write(ctx, func(q db.CoreConn) error {
		for _, row := range [][]any{
			{h.key, "2026-10-01T00:00:00.000Z", "2026-10-01T00:00:00.000Z"},
			{h.key, "2026-12-04T00:00:00.000Z", "2026-12-04T00:00:00.000Z"},
		} {
			if _, err := q.ExecContext(ctx, `INSERT INTO agy_kickstarts (quota_key, resets_at, state, attempts, last_error, updated_at) VALUES (?, ?, 'done', 1, NULL, ?)`, row...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.k.Tick(ctx, nil)

	var kept []string
	if err := h.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT resets_at FROM agy_kickstarts ORDER BY resets_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				return err
			}
			kept = append(kept, r)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0] != "2026-12-04T00:00:00.000Z" {
		t.Fatalf("kept rows = %v, want only the 2026-12-04 row (the October row is older than 30 days)", kept)
	}
}
