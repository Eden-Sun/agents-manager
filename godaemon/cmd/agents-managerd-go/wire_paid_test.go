package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type gatedPaidPort struct {
	mu      sync.Mutex
	calls   int
	sent    chan struct{}
	release chan struct{}
}

func (p *gatedPaidPort) PortMode() ports.Mode { return ports.ModeLive }

func (p *gatedPaidPort) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	p.sent <- struct{}{}
	select {
	case <-p.release:
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("paid")), Request: req}, nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

func (p *gatedPaidPort) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestAPaidCallSentBeforeShutdownFinishesAndLands(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 18733 })
	port := &gatedPaidPort{sent: make(chan struct{}, 1), release: make(chan struct{})}
	c.outbound.http = port
	landed := make(chan error, 1)
	c.background("paid test")(func(ctx context.Context) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://paid.test/v1/messages", nil)
		if err != nil {
			landed <- err
			return
		}
		resp, err := c.paidHTTPPort().RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		landed <- err
	})
	<-port.sent
	c.state.Stop()
	close(port.release)
	select {
	case err := <-landed:
		if err != nil {
			t.Fatalf("the paid call was canceled by shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the paid call never finished")
	}
	c.state.Background.Wait()
}

func TestNoPaidCallStartsOrGoesOutOnceShutdownBegins(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 18734 })
	port := &gatedPaidPort{sent: make(chan struct{}, 1), release: make(chan struct{})}
	c.outbound.http = port
	close(port.release)
	c.state.Stop()
	ran := false
	c.background("paid test")(func(context.Context) { ran = true })
	c.state.Background.Wait()
	if ran {
		t.Fatal("a paid task started after shutdown began")
	}
	req, err := http.NewRequest(http.MethodPost, "https://paid.test/v1/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.paidHTTPPort().RoundTrip(req); err == nil {
		t.Fatal("a paid request went out after shutdown began")
	}
	if n := port.count(); n != 0 {
		t.Fatalf("the paid port saw %d requests after shutdown, want 0", n)
	}
}

func TestTheShutdownWaitMatchesRust(t *testing.T) {
	if backgroundShutdownWait != 30*time.Second {
		t.Fatalf("backgroundShutdownWait = %v, want 30s (daemon/src/serve.rs BACKGROUND_SHUTDOWN_WAIT)", backgroundShutdownWait)
	}
}
