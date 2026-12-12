package hostchain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
)

type cancelAwareAgy struct {
	started   chan struct{}
	release   chan struct{}
	once      sync.Once
	installs  atomic.Int32
	redetects atomic.Int32
}

func (a *cancelAwareAgy) Install(ctx context.Context, host string) (agyinstall.Installed, error) {
	a.installs.Add(1)
	a.once.Do(func() { close(a.started) })
	<-a.release
	if err := ctx.Err(); err != nil {
		return agyinstall.Installed{}, err
	}
	a.redetects.Add(1)
	return agyinstall.Installed{Host: host, To: "1.3.0"}, nil
}

func TestAnAgyInstallKeepsGoingWhenTheRequestIsCanceled(t *testing.T) {
	agy := &cancelAwareAgy{started: make(chan struct{}), release: make(chan struct{})}
	var noted atomic.Int32
	rt := &Runtime{
		Agy:          agy,
		ClearAttempt: func(context.Context, string, string) {},
		NoteInstalled: func(_ context.Context, kind, host, version string) {
			if kind == "agy" && host == "local" && version == "1.3.0" {
				noted.Add(1)
			}
		},
	}
	serveAuthed := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("ui-token")})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, _, err := postAgyInstall(rt, r)
		if err != nil {
			t.Errorf("install returned %v", err)
			status = http.StatusInternalServerError
		}
		w.WriteHeader(status)
	}))

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/hosts/local/agy/install", nil).WithContext(ctx)
	req.SetPathValue("name", "local")
	req.Header.Set("X-AM-Token", "ui-token")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		serveAuthed.ServeHTTP(rec, req)
		close(done)
	}()

	select {
	case <-agy.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the install never started")
	}
	cancel()
	close(agy.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not return")
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 after the request went away mid-install: %s", rec.Code, rec.Body.String())
	}
	if got := agy.installs.Load(); got != 1 {
		t.Fatalf("installs = %d, want 1", got)
	}
	if got := agy.redetects.Load(); got != 1 {
		t.Fatalf("re-detections = %d, want 1: the install was cut off by the canceled request", got)
	}
	if got := noted.Load(); got != 1 {
		t.Fatalf("NoteInstalled = %d, want 1", got)
	}
}
