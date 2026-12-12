package preview

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type expiredContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (c *expiredContext) Deadline() (time.Time, bool) { return time.Now().Add(time.Minute), true }
func (c *expiredContext) Done() <-chan struct{}       { return c.done }
func (c *expiredContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *expiredContext) expire() { c.once.Do(func() { close(c.done) }) }

type deadlineHerdr struct {
	*fakeHerdr
	ctx        *expiredContext
	step       string
	generation atomic.Uint64
	closeCalls atomic.Int32
}

func (h *deadlineHerdr) PaneSendText(ctx context.Context, f ports.HostFence, s ports.SessionID, id, text string) error {
	if h.step == "text" {
		h.ctx.expire()
		return context.DeadlineExceeded
	}
	return h.fakeHerdr.PaneSendText(ctx, f, s, id, text)
}
func (h *deadlineHerdr) PaneSendKeys(ctx context.Context, f ports.HostFence, s ports.SessionID, id string, keys []string) error {
	if h.step == "enter" {
		h.ctx.expire()
		return context.DeadlineExceeded
	}
	return h.fakeHerdr.PaneSendKeys(ctx, f, s, id, keys)
}
func (h *deadlineHerdr) PaneClose(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) error {
	h.closeCalls.Add(1)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup has no deadline")
	}
	if h.generation.Load() != f.Generation {
		return errors.New("stale fence")
	}
	return h.fakeHerdr.PaneClose(ctx, f, s, id)
}

func TestPreviewClosesPaneWithFreshDeadlineAfterSendExpires(t *testing.T) {
	for _, step := range []string{"text", "enter"} {
		t.Run(step, func(t *testing.T) {
			ctx := &expiredContext{Context: context.Background(), done: make(chan struct{})}
			h := &deadlineHerdr{fakeHerdr: newFakeHerdr(), ctx: ctx, step: step}
			h.generation.Store(4)
			env := localEnv(h.fakeHerdr)
			env.Herdr = h
			if _, err := env.Spawn(ctx, "p0", "/repo", "run"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error=%v", err)
			}
			if h.closeCalls.Load() != 1 || len(h.panes) != 0 {
				t.Fatalf("calls=%d panes=%v", h.closeCalls.Load(), h.panes)
			}
		})
	}
}

func TestPreviewCleanupKeepsTheOriginalFence(t *testing.T) {
	ctx := &expiredContext{Context: context.Background(), done: make(chan struct{})}
	h := &deadlineHerdr{fakeHerdr: newFakeHerdr(), ctx: ctx, step: "text"}
	h.generation.Store(5)
	env := localEnv(h.fakeHerdr)
	env.Herdr = h
	if _, err := env.Spawn(ctx, "p0", "/repo", "run"); err == nil {
		t.Fatal("expected send failure")
	}
	if h.closeCalls.Load() != 1 || len(h.panes) != 1 {
		t.Fatalf("calls=%d panes=%v", h.closeCalls.Load(), h.panes)
	}
}

type gatedPreviewEnv struct {
	*fakeEnv
	entered     chan struct{}
	release     chan struct{}
	expire      *expiredContext
	closeCtxErr atomic.Bool
}

func (e *gatedPreviewEnv) Spawn(ctx context.Context, target, cwd, cmd string) (string, error) {
	id, err := e.fakeEnv.Spawn(ctx, target, cwd, cmd)
	if e.entered != nil {
		close(e.entered)
		<-e.release
	}
	if e.expire != nil {
		e.expire.expire()
	}
	return id, err
}
func (e *gatedPreviewEnv) ClosePane(ctx context.Context, id string) bool {
	if ctx.Err() != nil {
		e.closeCtxErr.Store(true)
		return false
	}
	if _, ok := ctx.Deadline(); !ok {
		e.closeCtxErr.Store(true)
		return false
	}
	return e.fakeEnv.ClosePane(ctx, id)
}

type gatedPreviewEnvs struct{ env Env }

func (e gatedPreviewEnvs) ForRun(context.Context, db.Run) (Env, error) { return e.env, nil }
func (e gatedPreviewEnvs) Fallback() Env                               { return e.env }
func (e gatedPreviewEnvs) ForBot(context.Context, string) (Env, bool)  { return e.env, true }
func (e gatedPreviewEnvs) Remote(string) Env                           { return e.env }

func TestPreviewClosesUnregisteredPaneAfterDeadline(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("deadline")
	ctx := &expiredContext{Context: context.Background(), done: make(chan struct{})}
	env := &gatedPreviewEnv{fakeEnv: r.fake, expire: ctx}
	r.svc.d.Envs = gatedPreviewEnvs{env}
	if _, err := r.svc.Start(ctx, bot, StartReq{}); err == nil {
		t.Fatal("expected expired registration to fail")
	}
	if env.closeCtxErr.Load() || len(r.fake.closedPanes()) != 1 || r.row(bot) != nil {
		t.Fatalf("closed=%v badContext=%v row=%v", r.fake.closedPanes(), env.closeCtxErr.Load(), r.row(bot))
	}
}

type slowCleanupHerdr struct {
	*fakeHerdr
	inspects int
}

func (h *slowCleanupHerdr) PaneGet(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) (*ports.HerdrPaneInfo, error) {
	h.inspects++
	if h.inspects == 1 {
		select {
		case <-time.After(11 * time.Second):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.fakeHerdr.PaneGet(ctx, f, s, id)
}

func (h *slowCleanupHerdr) PaneClose(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) error {
	select {
	case <-time.After(5 * time.Second):
		return h.fakeHerdr.PaneClose(ctx, f, s, id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type slowCleanupEnv struct {
	Env
	local  LocalEnv
	expire func()
}

func (e slowCleanupEnv) Spawn(ctx context.Context, target, cwd, cmd string) (string, error) {
	pane, err := e.local.Spawn(ctx, target, cwd, cmd)
	if err == nil {
		e.expire()
	}
	return pane, err
}

func (e slowCleanupEnv) ClosePane(ctx context.Context, pane string) bool {
	return e.local.ClosePane(ctx, pane)
}

func TestPreviewRegistrationFailureClosesPaneAfterSlowInspection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSerialRig(t)
		bot := r.runningBot("slow-cleanup")
		ctx := &expiredContext{Context: t.Context(), done: make(chan struct{})}
		h := &slowCleanupHerdr{fakeHerdr: newFakeHerdr()}
		local := localEnv(h.fakeHerdr)
		local.Herdr = h
		r.svc.d.Envs = gatedPreviewEnvs{env: slowCleanupEnv{Env: r.fake, local: local, expire: ctx.expire}}

		if _, err := r.svc.Start(ctx, bot, StartReq{}); err == nil {
			t.Fatal("expected expired registration to fail")
		}
		if len(h.panes) != 0 || !strings.Contains(h.joined(), "local@4/main close p1") || r.row(bot) != nil {
			t.Fatalf("registration cleanup left panes=%v, calls:\n%s", h.panes, h.joined())
		}
	})
}

func TestPreviewShutdownRejectsNewOperationsAndWaitsForRegistration(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("shutdown")
	life, stop := context.WithCancel(context.Background())
	defer stop()
	r.svc.d.Lifetime = life
	env := &gatedPreviewEnv{fakeEnv: r.fake, entered: make(chan struct{}), release: make(chan struct{})}
	r.svc.d.Envs = gatedPreviewEnvs{env}
	done := make(chan error, 1)
	go func() { _, err := r.svc.Start(context.Background(), bot, StartReq{}); done <- err }()
	<-env.entered
	stop()
	next := make(chan error, 1)
	go func() { _, err := r.svc.Start(context.Background(), bot, StartReq{}); next <- err }()
	select {
	case err := <-next:
		if err == nil {
			close(env.release)
			<-done
			t.Fatal("start accepted during shutdown")
		}
	case <-time.After(2 * time.Second):
		close(env.release)
		<-done
		<-next
		t.Fatal("start blocked during shutdown")
	}
	if _, err := r.svc.Stop(context.Background(), bot); err == nil {
		close(env.release)
		<-done
		t.Fatal("stop accepted during shutdown")
	}
	close(env.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.svc.Wait()
	if row := r.row(bot); row == nil || row.PaneID == nil || *row.PaneID != "prev-0" {
		t.Fatalf("unregistered pane: %+v", row)
	}
	if len(r.fake.spawns()) != 1 {
		t.Fatalf("spawns=%v", r.fake.spawns())
	}
}

func TestPreviewWaitJoinsActiveOperationBeforeReturning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := &Service{d: Deps{Lifetime: life}}
		if !s.begin() {
			t.Fatal("initial operation refused")
		}
		stop()
		done := make(chan struct{})
		go func() { s.Wait(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("returned while operation was active")
		default:
		}
		if s.begin() {
			s.wg.Done()
			t.Fatal("accepted operation while waiting")
		}
		s.wg.Done()
		<-done
	})
}

func TestPreviewRejectsOperationsAsSoonAsLifetimeEnds(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	s := &Service{d: Deps{Lifetime: life}}
	stop()
	if s.begin() {
		s.wg.Done()
		t.Fatal("accepted operation after shutdown")
	}
}

func TestPreviewStopIsRejectedDuringShutdown(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("stop-shutdown")
	r.start(bot, StartReq{})
	life, stop := context.WithCancel(context.Background())
	r.svc.d.Lifetime = life
	stop()
	_, err := r.svc.Stop(context.Background(), bot)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.HTTPStatus() != 503 || len(r.fake.closedPanes()) != 0 {
		t.Fatalf("error=%v closed=%v", err, r.fake.closedPanes())
	}
}
