package access

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeRust(t *testing.T, status *int, body *string, calls *int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if r.Method != http.MethodGet || r.URL.Path != "/api/settings/external-access" || r.Header.Get("X-AM-Token") != "ui" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(*status)
		_, _ = io.WriteString(w, *body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRustStateFollowsWhatRustIsServingNotWhatTheConfigSays(t *testing.T) {
	status, body, calls := 200, "", 0
	state := rustProbe(fakeRust(t, &status, &body, &calls), func() (string, error) { return "ui", nil })
	for _, c := range []struct {
		status int
		body   string
		want   State
	}{
		{200, `{"enabled":true,"available":false,"urls":[]}`, Disabled},
		{200, `{"enabled":true,"available":true,"urls":[]}`, Enabled},
		{200, `{"enabled":false,"available":true,"urls":[]}`, Enabled},
		{200, `{"enabled":false,"available":false,"urls":[]}`, Disabled},
		{503, `{"available":true}`, Disabled},
		{503, `{"error":"starting","message":"daemon startup is still in progress"}`, Deferred},
		{503, `{"error":"db_unavailable"}`, Disabled},
		{200, `not json`, Disabled},
		{200, `{}`, Disabled},
	} {
		status, body = c.status, c.body
		if got := state(); got != c.want {
			t.Errorf("%d %s = %v, want %v", c.status, c.body, got, c.want)
		}
	}
}

func TestRustStateFailsClosedWithoutALoopbackUpstreamThatAnswers(t *testing.T) {
	for _, upstream := range []string{"http://127.0.0.1:1", "http://" + tailscale + ":7788", "://bad"} {
		if RustState(upstream, func() (string, error) { return "ui", nil })() != Disabled {
			t.Fatal(upstream)
		}
	}
}

func TestOnlyRequestsThatNeedExternalAccessAskRust(t *testing.T) {
	status, body, calls := 200, `{"available":true}`, 0
	h := Guard(Options{ExternalState: rustProbe(fakeRust(t, &status, &body, &calls), func() (string, error) { return "ui", nil })})(passthrough(&seen{}))
	serve := func(host, peer string) int {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.Host, r.RemoteAddr = host, peer
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := serve("localhost:7791", "127.0.0.1:5555"); code != 200 || calls != 0 {
		t.Fatal("local", code, calls)
	}
	if code := serve("box.tail123.ts.net", "127.0.0.1:5555"); code != 200 || calls != 1 {
		t.Fatal("external while on", code, calls)
	}
	body = `{"enabled":true,"available":false}`
	if code := serve("box.tail123.ts.net", "127.0.0.1:5555"); code != 403 || calls != 2 {
		t.Fatal("external after Rust closed", code, calls)
	}
}
