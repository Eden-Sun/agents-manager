package hostlogin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type h12AgyLogout struct {
	removed bool
	err     error
	calls   int
	last    string
}

func (f *h12AgyLogout) Logout(_ context.Context, host string) (bool, error) {
	f.calls++
	f.last = host
	return f.removed, f.err
}

func h12Serve(t *testing.T, fake *h12AgyLogout) http.Handler {
	t.Helper()
	Configure(Runtime{AgyLogout: fake})
	t.Cleanup(Reset)
	rv := auth.Resolver{UIToken: auth.Fixed("ui-token-for-tests")}
	return auth.Middleware(rv)(serve(agyLogout))
}

func h12Request(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/hosts/m4p/agy/logout", nil)
	r.SetPathValue("name", "m4p")
	r.Header.Set("X-AM-Token", "ui-token-for-tests")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestAgyLogoutMapsOutcomes(t *testing.T) {
	fake := &h12AgyLogout{removed: true}
	h := h12Serve(t, fake)
	rec := h12Request(t, h)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"removed":true}` {
		t.Fatalf("removed: status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.calls != 1 || fake.last != "m4p" {
		t.Fatalf("calls = %d host = %q", fake.calls, fake.last)
	}
	fake.removed = false
	rec = h12Request(t, h)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"removed":false}` {
		t.Fatalf("not removed: status %d body %s", rec.Code, rec.Body.String())
	}
	fake.err = quota.ErrAgyLogoutUnknownHost
	rec = h12Request(t, h)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"what":"host"`) {
		t.Fatalf("unknown host: status %d body %s", rec.Code, rec.Body.String())
	}
	fake.err = quota.ErrAgyLogoutSuperseded
	rec = h12Request(t, h)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "host_superseded") || !strings.Contains(body, `"retryable":true`) {
		t.Fatalf("superseded: status %d body %s", rec.Code, body)
	}
	fake.err = errors.New("shell exploded")
	rec = h12Request(t, h)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream: status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestKindLogoutAgyUsesAgyPath(t *testing.T) {
	fake := &h12AgyLogout{removed: true}
	Configure(Runtime{AgyLogout: fake})
	t.Cleanup(Reset)
	rv := auth.Resolver{UIToken: auth.Fixed("ui-token-for-tests")}
	h := auth.Middleware(rv)(serve(kindLogout))
	r := httptest.NewRequest(http.MethodPost, "/api/hosts/m4p/kinds/agy/logout", nil)
	r.SetPathValue("name", "m4p")
	r.SetPathValue("kind", "agy")
	r.Header.Set("X-AM-Token", "ui-token-for-tests")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"removed":true}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}
