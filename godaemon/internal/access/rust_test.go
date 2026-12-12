package access

import (
	"bufio"
	"io"
	"net"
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

func TestRustStateFailsClosedWithoutALoopbackUpstream(t *testing.T) {
	for _, upstream := range []string{"http://" + tailscale + ":7788", "://bad"} {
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

func rawRust(t *testing.T, answer func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if _, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
					answer(c)
				}
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

func TestRustStateDefersOnlyWhenRustDidNotAnswer(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	for name, c := range map[string]struct {
		upstream string
		want     State
	}{
		"connection refused": {dead.URL, Deferred},
		"no answer in time":  {rawRust(t, func(net.Conn) { <-release }), Deferred},
		"hangs up":           {rawRust(t, func(net.Conn) {}), Deferred},
		"dies mid-answer": {rawRust(t, func(c net.Conn) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 90\r\n\r\n{\"available\":")
		}), Deferred},
		"not HTTP":    {rawRust(t, func(c net.Conn) { _, _ = io.WriteString(c, "SSH-2.0-x\r\n\r\n") }), Disabled},
		"answers 401": {rawRust(t, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 401 X\r\nContent-Length: 0\r\n\r\n") }), Disabled},
		"answers closed": {rawRust(t, func(c net.Conn) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 19\r\n\r\n{\"available\":false}")
		}), Disabled},
	} {
		if got := RustState(c.upstream, func() (string, error) { return "ui", nil })(); got != c.want {
			t.Errorf("%s = %v, want %v", name, got, c.want)
		}
	}
}
