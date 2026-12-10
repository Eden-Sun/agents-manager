package admin

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type gatedTransport struct {
	inner   Transport
	gate    string
	mu      sync.Mutex
	parked  bool
	entered chan struct{}
	release chan struct{}
}

func (g *gatedTransport) wait(ctx context.Context, script string) error {
	g.mu.Lock()
	hit := g.gate != "" && !g.parked && strings.Contains(script, g.gate)
	if hit {
		g.parked = true
	}
	g.mu.Unlock()
	if !hit {
		return nil
	}
	close(g.entered)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gatedTransport) Exec(ctx context.Context, f ports.HostFence, script string, stdin []byte, timeout time.Duration) ([]byte, error) {
	if err := g.wait(ctx, script); err != nil {
		return nil, err
	}
	return g.inner.Exec(ctx, f, script, stdin, timeout)
}

func (g *gatedTransport) Stream(ctx context.Context, f ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	if err := g.wait(ctx, script); err != nil {
		return nil, err
	}
	return g.inner.Stream(ctx, f, script, stdin)
}

func (f *fakeHost) gate(gate string) *gatedTransport {
	g := &gatedTransport{inner: f.conn.IO, gate: gate, entered: make(chan struct{}), release: make(chan struct{})}
	f.conn.IO = g
	return g
}

func (e *testEnv) shareBot(t *testing.T, f *fakeHost, id, profile string) (string, string) {
	t.Helper()
	ws := filepath.Join(f.home, "shared-bots", id)
	if err := os.MkdirAll(filepath.Join(ws, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := core.InsertShareBot(bg, e.store.DB, id, profile, ws); err != nil {
		t.Fatal(err)
	}
	ob := filepath.Join(f.home, ".config/agents-manager/outbox", id)
	if err := os.MkdirAll(ob, 0o700); err != nil {
		t.Fatal(err)
	}
	return ws, filepath.Join(ob, ".am-share-keep")
}

func (e *testEnv) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := e.store.DB.Write(bg, func(c db.CoreConn) error {
		_, err := c.ExecContext(bg, q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	n := 0
	if err := e.store.DB.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(bg, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *testEnv) pending(t *testing.T) []core.KeepPending {
	t.Helper()
	p, err := e.store.PendingKeeps(bg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func remoteKeepEnv(t *testing.T, host string) (*testEnv, *fakeHost) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, host, MinClaude, false)
	bindHost(t, e, host)
	return e, f
}

func TestRemoteKeepMarksFollowStartupAndRevokeAndADownHostOnlyWarns(t *testing.T) {
	e, f := remoteKeepEnv(t, "rs4-keep-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	f.info.connected.Store(false)
	KeepShareOutboxes(bg, e.keepDeps())
	if exists(mark) {
		t.Fatal("主機斷線：沒有標記")
	}
	f.info.connected.Store(true)
	KeepShareOutboxes(bg, e.keepDeps())
	if !exists(mark) {
		t.Fatal("開機補標記")
	}
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if err := RevokeBotShare(bg, e.keepDeps(), "b1"); err != nil {
		t.Fatal(err)
	}
	if exists(mark) {
		t.Fatal("revoke 拿掉遠端標記")
	}
	if len(e.marked) != 1 || e.marked[0] != "-b1" {
		t.Fatalf("local unmark too: %v", e.marked)
	}
}

func TestARevokeWhileTheHostIsDownIsRecordedAsPendingAndTheTokenStillDies(t *testing.T) {
	e, f := remoteKeepEnv(t, "n38-down-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	if tok, err := core.EnableShare(bg, e.store.DB, "b1"); err != nil || tok == nil {
		t.Fatal(err)
	}
	KeepShareOutboxes(bg, e.keepDeps())
	if !exists(mark) {
		t.Fatal("連線時開機補標記")
	}
	f.info.connected.Store(false)
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if err := RevokeBotShare(bg, e.keepDeps(), "b1"); err != nil {
		t.Fatal(err)
	}
	if e.count(t, "SELECT COUNT(*) FROM bot_shares WHERE bot_id = 'b1'") != 0 {
		t.Fatal("token 即刻作廢")
	}
	if !exists(mark) {
		t.Fatal("斷線時拿不掉")
	}
	p := e.pending(t)
	if len(p) != 1 || p[0].Host != "n38-down-app" || p[0].BotID != "b1" {
		t.Fatalf("%v", p)
	}
}

func TestThePeriodicPassRemovesAStaleMarkAfterReconnectEvenWhenTheShareRowIsGone(t *testing.T) {
	e, f := remoteKeepEnv(t, "n38-reconcile-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	KeepShareOutboxes(bg, e.keepDeps())
	f.info.connected.Store(false)
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if err := RevokeBotShare(bg, e.keepDeps(), "b1"); err != nil {
		t.Fatal(err)
	}
	e.exec(t, "DELETE FROM shared_bots WHERE bot_id = 'b1'")
	if len(e.pending(t)) != 1 {
		t.Fatal("pending")
	}
	f.info.connected.Store(true)
	DrainKeepPending(bg, e.keepDeps())
	if exists(mark) || len(e.pending(t)) != 0 {
		t.Fatal("補做：拿掉已刪 bot 的標記")
	}
}

func TestABootTimeMarkMissedWhileOfflineIsPlacedByThePeriodicPass(t *testing.T) {
	e, f := remoteKeepEnv(t, "n38-boot-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	f.info.connected.Store(false)
	KeepShareOutboxes(bg, e.keepDeps())
	if exists(mark) || len(e.pending(t)) != 1 {
		t.Fatal("離線的補標記記成欠著")
	}
	DrainKeepPending(bg, e.keepDeps())
	if len(e.pending(t)) != 1 {
		t.Fatal("still offline: stays pending")
	}
	f.info.connected.Store(true)
	DrainKeepPending(bg, e.keepDeps())
	if !exists(mark) || len(e.pending(t)) != 0 {
		t.Fatal("回來後巡邏補上")
	}
}

func TestAStaleRemovalNeverStripsTheMarkOfALiveShareBot(t *testing.T) {
	e, f := remoteKeepEnv(t, "n38-stale-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	if err := e.store.QueueKeep(bg, "n38-stale-app", "b1"); err != nil {
		t.Fatal(err)
	}
	DrainKeepPending(bg, e.keepDeps())
	if !exists(mark) || len(e.pending(t)) != 0 {
		t.Fatal("現役 bot：補做是放")
	}
}

func TestAProjectRevokeWithOneHostDownStillKillsEveryTokenAndKeepsOnlyTheFailedMarkPending(t *testing.T) {
	e, f := remoteKeepEnv(t, "n38-project-app")
	e.shareBot(t, f, "b1", core.ProfileRestricted)
	e.shareBot(t, f, "b2", core.ProfileRestricted)
	for _, id := range []string{"b1", "b2"} {
		if tok, err := core.EnableShare(bg, e.store.DB, id); err != nil || tok == nil {
			t.Fatal(err)
		}
	}
	KeepShareOutboxes(bg, e.keepDeps())
	f.info.connected.Store(false)
	kicked := []string{}
	d := e.keepDeps()
	d.Kick = func(id string) { kicked = append(kicked, id) }
	if err := RevokeProjectShares(bg, d, "p1"); err != nil {
		t.Fatal(err)
	}
	if e.count(t, "SELECT COUNT(*) FROM bot_shares WHERE bot_id IN ('b1','b2')") != 0 {
		t.Fatal("token 全部作廢")
	}
	if len(e.pending(t)) != 2 || len(kicked) != 2 {
		t.Fatalf("pending %v kicked %v", e.pending(t), kicked)
	}
}

func TestARemovalStuckInSSHCannotStripAMarkThatARestorePlacedAfterIt(t *testing.T) {
	e, f := remoteKeepEnv(t, "i1266-removal-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	KeepShareOutboxes(bg, e.keepDeps())
	if !exists(mark) {
		t.Fatal("前置")
	}
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if err := e.store.QueueKeep(bg, "i1266-removal-app", "b1"); err != nil {
		t.Fatal(err)
	}
	g := f.gate(`"0" = "1"`)
	drained := make(chan struct{})
	go func() { DrainKeepPending(bg, e.keepDeps()); close(drained) }()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("拿掉的 ssh 沒有進到卡點")
	}
	e.exec(t, "UPDATE bots SET deleted_at = NULL WHERE id = 'b1'")
	restored := make(chan struct{})
	go func() { KeepNewRemoteShare(bg, e.keepDeps(), "b1"); close(restored) }()
	time.Sleep(200 * time.Millisecond)
	close(g.release)
	<-drained
	<-restored
	if !exists(mark) || len(e.pending(t)) != 0 {
		t.Fatal("restore 在後，標記必須在")
	}
}

func TestAPlacementStuckInSSHCannotLeaveAMarkOnABotDeletedAfterIt(t *testing.T) {
	e, f := remoteKeepEnv(t, "i1266-add-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	if err := e.store.QueueKeep(bg, "i1266-add-app", "b1"); err != nil {
		t.Fatal(err)
	}
	g := f.gate(`"1" = "1"`)
	drained := make(chan struct{})
	go func() { DrainKeepPending(bg, e.keepDeps()); close(drained) }()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("放上的 ssh 沒有進到卡點")
	}
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	revoked := make(chan error, 1)
	go func() { revoked <- RevokeBotShare(bg, e.keepDeps(), "b1") }()
	time.Sleep(200 * time.Millisecond)
	close(g.release)
	<-drained
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if exists(mark) || len(e.pending(t)) != 0 {
		t.Fatal("刪除在後，標記必須拿掉")
	}
}

func TestACancelledPassReleasesTheKeyForTheNextWriter(t *testing.T) {
	e, f := remoteKeepEnv(t, "i1266-cancel-app")
	_, mark := e.shareBot(t, f, "b1", core.ProfileRestricted)
	KeepShareOutboxes(bg, e.keepDeps())
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if err := e.store.QueueKeep(bg, "i1266-cancel-app", "b1"); err != nil {
		t.Fatal(err)
	}
	g := f.gate(`"0" = "1"`)
	ctx, cancel := context.WithCancel(bg)
	drained := make(chan struct{})
	go func() { DrainKeepPending(ctx, e.keepDeps()); close(drained) }()
	<-g.entered
	cancel()
	<-drained
	done := make(chan error, 1)
	go func() { done <- RevokeBotShare(bg, e.keepDeps(), "b1") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("取消的巡邏沒有放掉鎖")
	}
	if exists(mark) {
		t.Fatal("下一顆照常拿掉標記")
	}
	if p := e.pending(t); len(p) != 0 {
		t.Fatalf("%v", p)
	}
}

func TestKeepLocksArePrunedOnceUnheld(t *testing.T) {
	r1, err := keepLock(bg, "h", "a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if _, err := keepLock(ctx, "h", "a"); err == nil {
		t.Fatal("same key must wait")
	}
	r2, err := keepLock(bg, "h", "b")
	if err != nil {
		t.Fatal(err)
	}
	r1()
	r1()
	r2()
	r3, _ := keepLock(bg, "h", "c")
	defer r3()
	if n := keepLockCount(); n != 1 {
		t.Fatalf("unheld keys pruned: %d", n)
	}
}

func TestUnwiredKeepDepsDoNothing(t *testing.T) {
	KeepShareOutboxes(bg, KeepDeps{})
	DrainKeepPending(bg, KeepDeps{})
	KeepNewRemoteShare(bg, KeepDeps{}, "b1")
	if RevokeProjectShares(bg, KeepDeps{}, "p1") == nil {
		t.Fatal("revoke project must fail closed")
	}
}

type guardStore struct {
	share map[string]bool
	err   error
	hit   *string
}

func (g guardStore) IsShareBot(_ context.Context, id string) (bool, error) { return g.share[id], g.err }
func (g guardStore) ProjectHasLiveShareBot(context.Context, string) (*string, error) {
	return g.hit, g.err
}

func TestGuardsFromBotPrincipal(t *testing.T) {
	e := newTestEnv(t, `INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b1','trusted','/w','t');`)
	for _, c := range [][2]string{{"POST", "/api/bots/b1/stop"}, {"DELETE", "/api/bots/b1"}, {"DELETE", "/api/bots/b1/"}} {
		if got, ok := GuardsFromBotPrincipal(bg, e.store, c[0], c[1]); !ok || got != "b1" {
			t.Fatalf("%v → %q %v", c, got, ok)
		}
	}
	if _, ok := GuardsFromBotPrincipal(bg, e.store, "POST", "/api/bots/b1/restart"); ok {
		t.Fatal("重啟照准")
	}
	if _, ok := GuardsFromBotPrincipal(bg, e.store, "DELETE", "/api/bots/b2"); ok {
		t.Fatal("一般 bot 不受影響")
	}
	if got, ok := GuardsFromBotPrincipal(bg, e.store, "DELETE", "/api/projects/p1"); !ok || got != "b1" {
		t.Fatalf("project %q %v", got, ok)
	}
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	if _, ok := GuardsFromBotPrincipal(bg, e.store, "DELETE", "/api/projects/p1"); ok {
		t.Fatal("deleted share bot no longer guards the project")
	}
	broken := guardStore{err: context.DeadlineExceeded}
	if got, ok := GuardsFromBotPrincipal(bg, broken, "DELETE", "/api/bots/x"); !ok || got != "x" {
		t.Fatal("lookup error fails closed")
	}
	if got, ok := GuardsFromBotPrincipal(bg, broken, "DELETE", "/api/projects/p"); !ok || got != "" {
		t.Fatal("project lookup error fails closed")
	}
	if _, ok := GuardsFromBotPrincipal(bg, nil, "DELETE", "/api/bots/x"); !ok {
		t.Fatal("nil store fails closed")
	}
	if _, ok := GuardsFromBotPrincipal(bg, nil, "GET", "/api/bots/x"); ok {
		t.Fatal("unguarded route")
	}
	if _, ok := GuardsFromBotPrincipal(bg, nil, "DELETE", ""); ok {
		t.Fatal("empty path")
	}
}
