package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type handoffHooks struct {
	*fakeHooks
	calls     atomic.Int32
	started   chan string
	completed chan error
	release   chan struct{}
	once      sync.Once
	result    error
}

func (h *handoffHooks) ReconcileHost(ctx context.Context, host string) error {
	h.calls.Add(1)
	h.started <- host
	select {
	case <-h.release:
		h.completed <- ctx.Err()
		return h.result
	case <-ctx.Done():
		h.completed <- ctx.Err()
		return ctx.Err()
	}
}
func (h *handoffHooks) unblock() { h.once.Do(func() { close(h.release) }) }

type handoffTasks struct {
	*appstate.Background
	passed chan context.Context
}

func (b *handoffTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	b.passed <- ctx
	b.Background.Go(ctx, name, fn)
}
func handoffEnv(t *testing.T) (*coreEnv, *handoffHooks, *appstate.Background) {
	t.Helper()
	e, _ := routedEnv(t)
	bg := appstate.NewBackground()
	h := &handoffHooks{fakeHooks: &fakeHooks{}, started: make(chan string, 4), completed: make(chan error, 4), release: make(chan struct{})}
	e.rt.Projects = h
	e.rt.Tasks = bg
	t.Cleanup(func() { h.unblock(); bg.Stop(); bg.Wait() })
	return e, h, bg
}
func handoffRequest(ctx context.Context, body string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/api/projects/p1", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", coreUIToken)
	return r
}
func receiveHandoff[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for handoff")
		var zero T
		return zero
	}
}

func TestProjectHandoffReconcileOnlyOnTakeback(t *testing.T) {
	_, h, bg := handoffEnv(t)
	h.unblock()
	for _, body := range []string{`{"handed_off_to":"remote"}`, `{}`} {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), body))
		if w.Code != 200 {
			t.Fatalf("%s status=%d body=%s", body, w.Code, w.Body.String())
		}
	}
	bg.Wait()
	if n := h.calls.Load(); n != 0 {
		t.Fatalf("handoff and omission reconciled %d times", n)
	}
	h.unblock()
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), `{"handed_off_to":null}`))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if host := receiveHandoff(t, h.started); host != "local" {
		t.Fatalf("host=%q", host)
	}
	bg.Wait()
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("takeback reconciled %d times", n)
	}
}

func TestProjectTakebackRespondsBeforeReconcileAndSurvivesRequestCancellation(t *testing.T) {
	e, h, bg := handoffEnv(t)
	tasks := &handoffTasks{Background: bg, passed: make(chan context.Context, 1)}
	e.rt.Tasks = tasks
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(ctx, `{"handed_off_to":null}`))
		response <- w
	}()
	if host := receiveHandoff(t, h.started); host != "local" {
		t.Fatalf("host=%q", host)
	}
	w := receiveHandoff(t, response)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	taskCtx := receiveHandoff(t, tasks.passed)
	cancel()
	if err := taskCtx.Err(); err != nil {
		t.Fatalf("task inherited canceled request: %v", err)
	}
	h.unblock()
	if err := receiveHandoff(t, h.completed); err != nil {
		t.Fatalf("request cancellation reached reconcile: %v", err)
	}
	bg.Wait()
}

func TestProjectTakebackReconcileFailureDoesNotChangeResponse(t *testing.T) {
	_, h, bg := handoffEnv(t)
	h.result = errors.New("reconcile failed")
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	h.unblock()
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), `{"handed_off_to":null}`))
	bg.Wait()
	if w.Code != 200 || !strings.Contains(logs.String(), "reconcile after taking a project back failed") {
		t.Fatalf("status=%d log=%s", w.Code, logs.String())
	}
}

func TestProjectHandoffLogContainsHostAndNull(t *testing.T) {
	_, h, bg := handoffEnv(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	h.unblock()
	for _, body := range []string{`{"handed_off_to":"remote"}`, `{"handed_off_to":null}`} {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), body))
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
	bg.Wait()
	if !strings.Contains(logs.String(), "handed_off_to=remote") || !strings.Contains(logs.String(), "handed_off_to=<nil>") || strings.Contains(logs.String(), "handed_off_to=0x") {
		t.Fatalf("log=%s", logs.String())
	}
}

func TestProjectTakebackReconcileStopsOnShutdown(t *testing.T) {
	_, h, bg := handoffEnv(t)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), `{"handed_off_to":null}`))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	receiveHandoff(t, h.started)
	bg.Stop()
	if err := receiveHandoff(t, h.completed); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown context error=%v", err)
	}
	bg.Wait()
}

func TestProjectTakebackWithoutHooksOrProjectDoesNotReconcile(t *testing.T) {
	e, h, bg := handoffEnv(t)
	tasks := &handoffTasks{Background: bg, passed: make(chan context.Context, 2)}
	e.rt.Tasks = tasks
	e.rt.Projects = nil
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(context.Background(), `{"handed_off_to":null}`))
	if w.Code != 200 {
		t.Fatalf("nil hooks status=%d body=%s", w.Code, w.Body.String())
	}
	bg.Wait()
	e.rt.Projects = h
	r := httptest.NewRequest(http.MethodPatch, "/api/projects/missing", strings.NewReader(`{"handed_off_to":null}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", coreUIToken)
	w = httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	bg.Wait()
	if w.Code != 200 || h.calls.Load() != 0 || len(tasks.passed) != 1 {
		t.Fatalf("missing status=%d calls=%d tasks=%d", w.Code, h.calls.Load(), len(tasks.passed))
	}
}

type cancelAfterPatch struct {
	ConfigWriter
	cancel context.CancelFunc
}

func (c cancelAfterPatch) PatchProject(ctx context.Context, id string, p ProjectPatch) error {
	if err := c.ConfigWriter.PatchProject(ctx, id, p); err != nil {
		return err
	}
	c.cancel()
	return nil
}

func TestProjectTakebackLookupSurvivesRequestDisconnectAfterWrite(t *testing.T) {
	e, h, bg := handoffEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.rt.Config = cancelAfterPatch{ConfigWriter: e.cfg, cancel: cancel}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, handoffRequest(ctx, `{"handed_off_to":null}`))
	if host := receiveHandoff(t, h.started); host != "local" {
		t.Fatalf("host=%q", host)
	}
	h.unblock()
	if err := receiveHandoff(t, h.completed); err != nil {
		t.Fatalf("reconcile saw a canceled context: %v", err)
	}
	bg.Wait()
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("takeback reconciled %d times", n)
	}
}
