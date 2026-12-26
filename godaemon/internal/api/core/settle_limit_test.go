package core

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
)

func TestSettleWithoutDeadlineHasBoundedLifetime(t *testing.T) {
	out, cancel, err := settle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	deadline, ok := out.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > defaultSettleTimeout {
		t.Fatalf("deadline %v, present %v", deadline, ok)
	}
}

type settleOwned struct{}

func (settleOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}
func (settleOwned) OpsAlert(context.Context, string, string, string) {}

type settleProjection struct {
	*fakeConfig
	svc *projection.Service
}

func (s settleProjection) PatchProject(ctx context.Context, _ string, p ProjectPatch) error {
	return s.svc.UpdateAndProject(ctx, func(c *config.Config) error {
		c.Projects[0].Path = p.Relocate.New
		return nil
	})
}

type settleLockedRelocator struct {
	*fakeRelocator
	locks ports.BotLock
}

func (r settleLockedRelocator) Prepare(ctx context.Context, _ string, raw string) (*Relocation, error) {
	guard, err := r.locks.LockBot(ctx, "b1")
	if err != nil {
		return nil, err
	}
	return &Relocation{Old: "/old", New: raw, Host: "local", Label: "P1", Home: "/home", Release: guard.Unlock}, nil
}

func TestProjectWriteTimeoutReleasesBotAndProjectionLocks(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("b1", "b1", "fake-token")
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[server]\nlisten='127.0.0.1:7788'\n[[projects]]\nid='p1'\npath='/old'\nlabel='P1'\nhost='local'\n[[projects.bots]]\nid='b1'\nname='b1'\nkind='claude'\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	old := settleTimeout
	settleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { settleTimeout = old })
	e.rt.Config = settleProjection{e.cfg, &projection.Service{Config: store, Store: e.store, Owned: settleOwned{}}}
	e.rt.Relocator = settleLockedRelocator{e.reloc, e.rt.Locks}
	lock, err := localfs.New().LockExclusive(context.Background(), path+".lock")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.callCtx(context.Background(), user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("locked config write succeeded")
		}
	case <-time.After(3 * time.Second):
		_ = lock.Close()
		<-done
		t.Fatal("config write exceeded its limit")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	settleTimeout = old
	if _, err := e.callCtx(context.Background(), user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`); err != nil {
		t.Fatalf("next request could not acquire the locks: %v", err)
	}
}

type settleStore struct {
	*fakeConfig
	store *config.Store
}

func (s settleStore) PatchProject(ctx context.Context, _ string, p ProjectPatch) error {
	return s.store.Update(ctx, func(c *config.Config) error {
		c.Projects[0].Path = p.Relocate.New
		return nil
	})
}

func (s settleStore) RestoreProjectPath(ctx context.Context, _ string, p Relocation) error {
	return s.store.Update(ctx, func(c *config.Config) error {
		c.Projects[0].Path = p.Old
		return nil
	})
}

func expireSettled(t *testing.T) *expiringRequest {
	t.Helper()
	settled := newExpiringRequest()
	old := settleContext
	settleContext = func(context.Context) (context.Context, context.CancelFunc, error) {
		return settled, func() {}, nil
	}
	t.Cleanup(func() { settleContext = old })
	return settled
}

type expiringRequest struct {
	context.Context
	done chan struct{}
}

func newExpiringRequest() *expiringRequest {
	return &expiringRequest{Context: context.Background(), done: make(chan struct{})}
}

func (c *expiringRequest) expire()               { close(c.done) }
func (c *expiringRequest) Done() <-chan struct{} { return c.done }

func (c *expiringRequest) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

type expireRewrite struct {
	*fakeRelocator
	request *expiringRequest
}

func (r expireRewrite) RewriteDB(ctx context.Context, _ string, _ Relocation) error {
	r.request.expire()
	<-ctx.Done()
	return ctx.Err()
}

func TestProjectRestoreGetsANewDeadlineAfterRewriteExpires(t *testing.T) {
	e := newCoreEnv(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten='127.0.0.1:7788'\n[[projects]]\nid='p1'\npath='/old'\nlabel='P1'\nhost='local'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	e.rt.Config = settleStore{e.cfg, store}
	ctx := expireSettled(t)
	e.rt.Relocator = expireRewrite{e.reloc, ctx}
	_, err = e.callCtx(context.Background(), user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
	<-ctx.Done()
	if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("error %v, context %v", err, ctx.Err())
	}
	cfg, err := store.Get()
	if err != nil || cfg.Projects[0].Path != "/old" {
		t.Fatalf("config %+v, error %v", cfg.Projects, err)
	}
}

type observedRestore struct {
	settleStore
	remaining time.Duration
	err       error
}

func (s *observedRestore) RestoreProjectPath(ctx context.Context, id string, p Relocation) error {
	if deadline, ok := ctx.Deadline(); ok && ctx.Err() == nil {
		s.remaining = time.Until(deadline)
	}
	s.err = s.settleStore.RestoreProjectPath(ctx, id, p)
	return s.err
}

type expireRewriteLocked struct {
	*fakeRelocator
	request *expiringRequest
	path    string
	locked  chan io.Closer
}

func (r expireRewriteLocked) RewriteDB(ctx context.Context, _ string, _ Relocation) error {
	r.request.expire()
	<-ctx.Done()
	lock, err := localfs.New().LockExclusive(context.Background(), r.path+".lock")
	if err != nil {
		return err
	}
	r.locked <- lock
	return ctx.Err()
}

func TestProjectRestoreWithHeldLockIsBounded(t *testing.T) {
	e := newCoreEnv(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten='127.0.0.1:7788'\n[[projects]]\nid='p1'\npath='/old'\nlabel='P1'\nhost='local'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	old := settleTimeout
	settleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { settleTimeout = old })
	e.exec("UPDATE projects SET path='/old' WHERE id='p1'")
	observed := &observedRestore{settleStore: settleStore{e.cfg, store}}
	e.rt.Config = observed
	locked := make(chan io.Closer, 1)
	ctx := expireSettled(t)
	e.rt.Relocator = expireRewriteLocked{e.reloc, ctx, path, locked}
	done := make(chan error, 1)
	go func() {
		_, err := e.callCtx(context.Background(), user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
		done <- err
	}()
	var lock io.Closer
	select {
	case lock = <-locked:
	case err := <-done:
		t.Fatalf("rewrite did not acquire lock: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("rewrite did not reach lock")
	}
	select {
	case err := <-done:
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		if observed.remaining <= 0 || observed.remaining > settleTimeout || !errors.Is(observed.err, context.DeadlineExceeded) {
			t.Fatalf("RestoreProjectPath remaining=%v error=%v", observed.remaining, observed.err)
		}
		if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
			t.Fatalf("original error: %v", err)
		}
		w := httptest.NewRecorder()
		writeErr(w, err)
		if w.Code != 502 || !strings.Contains(w.Body.String(), "還原也失敗，設定與資料庫可能不一致") {
			t.Fatalf("restore failure response: %d %s", w.Code, w.Body.String())
		}
	case <-time.After(3 * time.Second):
		_ = lock.Close()
		<-done
		t.Fatal("restore did not finish within its limit")
	}
	disk, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := disk.Get()
	if err != nil || cfg.Projects[0].Path != "/new" {
		t.Fatalf("config after failed restore: %+v, error %v", cfg.Projects, err)
	}
	project, err := projectByID(context.Background(), e.rt.Store, "p1")
	if err != nil || project == nil || project.Path != "/old" {
		t.Fatalf("database after failed restore: %+v, error %v", project, err)
	}
	if e.reloc.begun != 1 || len(e.reloc.abandoned) != 0 {
		t.Fatalf("a move that could not be restored keeps its journal open: begun %d abandoned %v", e.reloc.begun, e.reloc.abandoned)
	}
}

type slowGitHubHooks struct{ *fakeHooks }

func (h slowGitHubHooks) DetectGitHub(ctx context.Context, _ string) {
	<-ctx.Done()
}

func TestSlowGitHubDetectionDoesNotFailACompletedProject(t *testing.T) {
	e := newCoreEnv(t)
	old := settleTimeout
	settleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { settleTimeout = old })
	e.rt.Config = createsRow{droppingConfig{e.cfg, func() {}, e.rt.Store}, e}
	e.rt.Projects = slowGitHubHooks{e.hooks}
	out, err := e.callCtx(context.Background(), user, postProject, "POST", "/api/projects", `{"path":"`+t.TempDir()+`"}`)
	if err != nil || out["project_id"] == nil {
		t.Fatalf("created project: %v, error: %v", out, err)
	}
}
