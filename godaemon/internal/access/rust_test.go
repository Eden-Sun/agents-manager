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
	state := rustProbe(fakeRust(t, &status, &body, &calls), "ui")
	for _, c := range []struct {
		status int
		body   string
		want   bool
	}{
		{200, `{"enabled":true,"available":false,"urls":[]}`, false},
		{200, `{"enabled":true,"available":true,"urls":[]}`, true},
		{200, `{"enabled":false,"available":true,"urls":[]}`, true},
		{200, `{"enabled":false,"available":false,"urls":[]}`, false},
		{503, `{"available":true}`, false},
		{503, `{"error":"starting","message":"daemon startup is still in progress"}`, true},
		{503, `{"error":"db_unavailable"}`, false},
		{200, `not json`, false},
		{200, `{}`, false},
	} {
		status, body = c.status, c.body
		if got := state(); got != c.want {
			t.Errorf("%d %s = %v, want %v", c.status, c.body, got, c.want)
		}
	}
}

func TestRustStateFailsClosedWithoutALoopbackUpstreamThatAnswers(t *testing.T) {
	for _, upstream := range []string{"http://127.0.0.1:1", "http://" + tailscale + ":7788", "://bad"} {
		if RustState(upstream, "ui")() {
			t.Fatal(upstream)
		}
	}
}

func TestOnlyRequestsThatNeedExternalAccessAskRust(t *testing.T) {
	status, body, calls := 200, `{"available":true}`, 0
	h := Guard(Options{ExternalEnabled: rustProbe(fakeRust(t, &status, &body, &calls), "ui")})(passthrough(&seen{}))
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
