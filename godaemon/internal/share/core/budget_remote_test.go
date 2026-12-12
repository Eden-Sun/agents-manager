//go:build unix

package core

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeRemote struct {
	mu        sync.Mutex
	connected bool
	key       string
	m         Measured
	err       error
	noKey     bool
	noHost    bool
	pruneErr  error
	calls     []string
}

func (f *fakeRemote) ConnKey(context.Context, string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "key")
	return f.key, !f.noKey
}

func (f *fakeRemote) Connected(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeRemote) Measure(_ context.Context, botID string) (Place, Measured, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "measure:"+botID)
	if !f.connected {
		return Place{}, Measured{}, errors.New("host down")
	}
	if f.err != nil {
		return Place{}, Measured{}, f.err
	}
	if f.noHost {
		return Place{Workspace: "/far/" + botID}, f.m, nil
	}
	return Place{Workspace: "/far/" + botID, Host: "remote-a", Conn: f.key}, f.m, nil
}

func (f *fakeRemote) PruneOutbox(_ context.Context, botID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "prune:"+botID)
	return f.pruneErr
}

func (f *fakeRemote) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func remoteStore(t *testing.T, f *fakeRemote) func(string) *Measured {
	t.Helper()
	s, shadow := testdb.ShadowStore(t, budgetSeed("/far/r1"))
	raw, err := sql.Open("sqlite", "file:"+shadow)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("UPDATE projects SET host = 'remote-a' WHERE id = 'p1'; UPDATE shared_bots SET workspace = '/far/t1' WHERE bot_id = 't1'"); err != nil {
		t.Fatal(err)
	}
	SetRemoteBudget(f)
	t.Cleanup(func() { SetRemoteBudget(nil); clearCached("r1"); clearCached("t1") })
	clearCached("r1")
	clearCached("t1")
	remoteTestStore = s
	return func(id string) *Measured {
		m, _, ok := Cached(id)
		if !ok {
			return nil
		}
		return &m
	}
}

var remoteTestStore *db.CoreStore

func TestARemoteRestrictedBotIsMeasuredAndRemembered(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", m: Measured{WorkspaceBytes: 8192, Files: 1}}
	cached := remoteStore(t, f)
	r, err := Refresh(ctx, remoteTestStore, t.TempDir(), "r1")
	if err != nil || r == nil || r.Before != nil || r.Now != f.m {
		t.Fatalf("%+v %v", r, err)
	}
	if c := cached("r1"); c == nil || *c != f.m {
		t.Fatalf("not remembered: %v", c)
	}
	if full, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil || full {
		t.Fatalf("%v %v", full, err)
	}
	if n := countCalls(f.seen(), "measure:r1"); n != 1 {
		t.Fatalf("a fresh value at the same place is reused: %v", f.seen())
	}
}

func TestRemoteIsFullFailsClosedWithoutAFreshValueOrAWayToMeasure(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1"}
	cached := remoteStore(t, f)
	if _, err := Refresh(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil {
		t.Fatal(err)
	}
	f.connected = false
	if full, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil || full {
		t.Fatalf("fresh value is used: %v %v", full, err)
	}
	clearCached("r1")
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("down host and no value: %v", err)
	}
	f.connected, f.err = true, errors.New("ssh: connection reset")
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("measure error: %v", err)
	}
	if c := cached("r1"); c != nil {
		t.Fatalf("an unmeasured value is not cached: %v", c)
	}
	SetRemoteBudget(nil)
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no remote budget wired: %v", err)
	}
}

func TestRemoteGuardsFailClosed(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", noKey: true}
	cached := remoteStore(t, f)
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a host without a connection: %v", err)
	}
	if _, err := Refresh(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("refresh, a host without a connection: %v", err)
	}
	for _, c := range f.seen() {
		if c != "key" {
			t.Fatalf("nothing is measured without a connection: %v", f.seen())
		}
	}
	f.noKey, f.noHost = false, true
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a measurement that names no host: %v", err)
	}
	if _, err := Refresh(ctx, remoteTestStore, t.TempDir(), "r1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("refresh, a measurement that names no host: %v", err)
	}
	if c := cached("r1"); c != nil {
		t.Fatalf("a measurement that names no host is not cached: %v", c)
	}
}

func TestAFullRemoteValueIsRecheckedWhileAnEmptyOneIsReused(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", m: Measured{Truncated: true}}
	remoteStore(t, f)
	if full, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil || !full {
		t.Fatalf("%v %v", full, err)
	}
	if full, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil || !full {
		t.Fatalf("%v %v", full, err)
	}
	measured := 0
	for _, c := range f.seen() {
		if c == "measure:r1" {
			measured++
		}
	}
	if measured != 1 {
		t.Fatalf("a fresh full value is reused within the recheck window: %v", f.seen())
	}
}

func TestASweepWithoutARemoteBudgetSkipsRemoteHosts(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", m: Measured{Truncated: true}}
	remoteStore(t, f)
	SetRemoteBudget(nil)
	if newly, err := Sweep(ctx, remoteTestStore, t.TempDir()); err != nil || len(newly) != 0 {
		t.Fatalf("%+v %v", newly, err)
	}
	if len(f.seen()) != 0 {
		t.Fatalf("%v", f.seen())
	}
}

func TestAFailedPruneStillMeasuresTheRestrictedBot(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", m: Measured{Truncated: true}, pruneErr: errors.New("untrusted")}
	remoteStore(t, f)
	newly, err := Sweep(ctx, remoteTestStore, t.TempDir())
	if err != nil || len(newly) != 1 || newly[0].BotID != "r1" {
		t.Fatalf("a failed prune only warns: %+v %v %v", newly, err, f.seen())
	}
}

func TestAnotherConnectionIsADifferentPlace(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1"}
	remoteStore(t, f)
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil {
		t.Fatal(err)
	}
	f.key = "c2"
	if _, err := IsFull(ctx, remoteTestStore, t.TempDir(), "r1"); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(f.seen(), "measure:r1"); n != 2 {
		t.Fatalf("a new connection is measured again: %v", f.seen())
	}
}

func TestTheSweepPrunesThenMeasuresRemoteBotsSkipsDownHostsAndAnnouncesOnce(t *testing.T) {
	ctx := context.Background()
	f := &fakeRemote{connected: true, key: "c1", m: Measured{WorkspaceBytes: 2 * SandboxMaxBytes, Files: 1}}
	cached := remoteStore(t, f)
	newly, err := Sweep(ctx, remoteTestStore, t.TempDir())
	if err != nil || len(newly) != 1 || newly[0].BotID != "r1" || !newly[0].Measured.Full() {
		t.Fatalf("%+v %v", newly, err)
	}
	seen := f.seen()
	prunes, measures, firstMeasure, prunedR1 := 0, 0, -1, -1
	for i, c := range seen {
		switch c {
		case "key":
		case "prune:r1", "prune:t1":
			prunes++
			if c == "prune:r1" {
				prunedR1 = i
			}
		case "measure:r1":
			measures++
			if firstMeasure < 0 {
				firstMeasure = i
			}
		default:
			t.Fatalf("unexpected call %q in %v", c, seen)
		}
	}
	if prunes != 2 || measures != 1 {
		t.Fatalf("both shares are pruned, only the restricted one measured: %v", seen)
	}
	if firstMeasure < 0 || prunedR1 < 0 || prunedR1 > firstMeasure {
		t.Fatalf("the restricted bot is pruned before it is measured: %v", seen)
	}
	if cached("t1") != nil {
		t.Fatal("a trusted share is not measured")
	}
	if again, _ := Sweep(ctx, remoteTestStore, t.TempDir()); len(again) != 0 {
		t.Fatalf("announced once: %+v", again)
	}
	f.connected = false
	before := len(f.seen())
	if down, _ := Sweep(ctx, remoteTestStore, t.TempDir()); len(down) != 0 {
		t.Fatalf("%+v", down)
	}
	if len(f.seen()) != before {
		t.Fatalf("a down host gets no calls: %v", f.seen()[before:])
	}
	if cached("r1") == nil {
		t.Fatal("the cache survives a down host")
	}
}

func countCalls(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if c == want {
			n++
		}
	}
	return n
}
