package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
)

func TestPathsTheMuxWouldRedirectReachRustUnrewritten(t *testing.T) {
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen", r.RequestURI)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer rust.Close()
	up, err := proxy.New(rust.URL)
	if err != nil {
		t.Fatal(err)
	}
	gate := httptest.NewServer(New(fstest.MapFS{"index.html": {Data: []byte("web")}, "a.js": {Data: []byte("js")}}, up, always))
	defer gate.Close()
	send := func(method, target string) (int, string) {
		conn, err := net.Dial("tcp", gate.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", method, target)
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Header.Get("X-Seen")
	}
	for _, method := range []string{"GET", "PUT"} {
		for _, target := range []string{
			"/api//capabilities", "//api/capabilities", "//", "/.", "/..", "/./a.js", "//a.js", "/a.js/.", "/healthz/..",
			"/api/identities/./disabled", "/api/identities/../disabled", "/api/identities//disabled", "/api/drafts//x/", "/api/x/./?q=/../y",
			"/api//a%2Fb/%2E%2E",
		} {
			if code, seen := send(method, target); code != http.StatusTeapot || seen != target {
				t.Fatalf("%s %s = %d, Rust saw %q", method, target, code, seen)
			}
		}
		for target, want := range map[string]string{"/api//a%2Fb{": "/api//a%2Fb%7B", "/api/a%2Fb/中": "/api/a%2Fb/%E4%B8%AD"} {
			if code, seen := send(method, target); code != http.StatusTeapot || seen != want {
				t.Fatalf("%s %s = %d, Rust saw %q, want %q", method, target, code, seen, want)
			}
		}
		for _, target := range []string{
			"/internal/emit", "//internal/emit", "/internal//emit", "/./internal/emit", "/x/../internal/emit", "/internal/./emit",
			"/internal/emit/.", "/x/%2E%2E/internal/emit", "/%2Finternal/emit", "/internal/x/..",
		} {
			if code, seen := send(method, target); code != http.StatusNotFound || seen != "" {
				t.Fatalf("%s %s = %d, Rust saw %q; /internal must stop at Go", method, target, code, seen)
			}
		}
		if code, _ := send(method, "/api//<"); code != http.StatusBadRequest {
			t.Fatalf("%s: the request-target check must run first, got %d", method, code)
		}
	}
	if code, seen := send("GET", "/a.js"); code != http.StatusOK || strings.Contains(seen, "a.js") {
		t.Fatalf("a clean static path stays on Go: %d %q", code, seen)
	}
}
