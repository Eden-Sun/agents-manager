package deps_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestOnlyResponsesGoProducedCarryTheServedByHeader(t *testing.T) {
	var asked []string
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Values(deps.ServedByHeader)...)
		w.Header().Set(deps.ServedByHeader, "go")
		switch r.URL.Path {
		case "/upgrade":
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "x")
			w.WriteHeader(http.StatusSwitchingProtocols)
		case "/hint":
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusOK)
		case "/plain":
			_, _ = io.WriteString(w, "rust")
		}
	}))
	defer rust.Close()
	up, err := proxy.New(rust.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := deps.Forwarded(up)
	front := httptest.NewServer(deps.MarkServed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/go" {
			_, _ = io.WriteString(w, "go")
			return
		}
		forward.ServeHTTP(w, r)
	})))
	defer front.Close()
	for path, want := range map[string]struct {
		status int
		header string
	}{
		"/go": {200, "go"}, "/plain": {200, ""}, "/empty": {200, ""}, "/hint": {103, ""}, "/upgrade": {101, ""},
	} {
		conn, err := net.Dial("tcp", front.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: x\r\nX-AM-Served-By: go\r\n\r\n", path)
		br := bufio.NewReader(conn)
		for {
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatal(path, err)
			}
			if got := resp.Header.Get(deps.ServedByHeader); got != want.header {
				t.Errorf("%s: %d carries %q, want %q", path, resp.StatusCode, got, want.header)
			}
			if resp.StatusCode == http.StatusEarlyHints {
				continue
			}
			if want.status != http.StatusEarlyHints && resp.StatusCode != want.status {
				t.Errorf("%s = %d, want %d", path, resp.StatusCode, want.status)
			}
			break
		}
		conn.Close()
	}
	if len(asked) != 0 {
		t.Fatalf("Rust saw the client's own header: %v", asked)
	}
}

func TestARelayedReadinessAnswerIsNotMarkedAsGo(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "testgroup")
	for ready, want := range map[bool]string{false: "", true: "go"} {
		configure(t, &rust{ready: ready})
		r := httptest.NewRequest("POST", "/test/write", nil)
		r.Header.Set("X-AM-Token", routeToken)
		w := httptest.NewRecorder()
		deps.MarkServed(routes.Handler(http.NotFoundHandler())).ServeHTTP(w, r)
		if got := w.Header().Get(deps.ServedByHeader); got != want {
			t.Errorf("ready=%v: %d carries %q, want %q", ready, w.Code, got, want)
		}
	}
}
