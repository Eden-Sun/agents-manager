package consolebalance

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type heldRefresh struct {
	inner   *fakeOpenAI
	sent    chan struct{}
	release chan struct{}
}

func (h heldRefresh) PortMode() ports.Mode { return h.inner.mode }

func (h heldRefresh) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != "/oauth/token" {
		return h.inner.RoundTrip(r)
	}
	h.sent <- struct{}{}
	select {
	case <-h.release:
		return h.inner.RoundTrip(r)
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

func TestARenewalInFlightWhenShutdownStartsIsStillSaved(t *testing.T) {
	g := newRig(t)
	g.login(t, time.Hour, "rt.OLD")
	g.openai.token = func() (int, string) {
		return 200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt.NEW"}`, token(time.Now().Add(240*time.Hour)))
	}
	held := heldRefresh{inner: g.openai, sent: make(chan struct{}, 1), release: make(chan struct{})}
	g.Service.HTTP = held
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); g.RunOpenAI(ctx) }()
	<-held.sent
	cancel()
	close(held.release)
	<-done
	if !strings.Contains(g.saved(t), "rt.NEW") {
		t.Fatal("the renewal in flight at shutdown was canceled: the server already issued the new refresh token, the local file still has the old one")
	}
}

func TestAHungRenewalAfterShutdownGivesUpWithinItsBudget(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.login(t, time.Hour, "rt.OLD")
		g.openai.hang, g.openai.reached = "/oauth/token", make(chan string, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); g.RunOpenAI(ctx) }()
		<-g.openai.reached
		cancel()
		<-done
		if strings.Contains(g.saved(t), "rt.NEW") {
			t.Fatal("a renewal that never answered must not be saved")
		}
	})
}
