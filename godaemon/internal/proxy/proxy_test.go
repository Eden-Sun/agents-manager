package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
)

func TestNewRejectsBadUpstream(t *testing.T) {
	for _, u := range []string{"", "127.0.0.1:7788", "ftp://127.0.0.1:7788", "http://"} {
		if _, err := New(u); err == nil {
			t.Fatalf("upstream %q must be rejected", u)
		}
	}
}

func TestForwardsPathQueryHeadersAndBody(t *testing.T) {
	var gotURI, gotAuth, gotBot, gotBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		gotBot = r.Header.Get("X-AM-Bot-Token")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte("up"))
	}))
	defer up.Close()
	h, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/state?x=1&y=2", strings.NewReader("payload"))
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-AM-Bot-Token", "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "up" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	if gotURI != "/api/state?x=1&y=2" || gotAuth != "Bearer t" || gotBot != "secret" || gotBody != "payload" {
		t.Fatalf("upstream saw uri=%q auth=%q bot=%q body=%q", gotURI, gotAuth, gotBot, gotBody)
	}
}

func TestSSEIsFlushedPerEvent(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer up.Close()
	h, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(h)
	defer front.Close()

	resp, err := http.Get(front.URL + "/events")
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	defer resp.Body.Close()
	defer close(release)
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(resp.Body).ReadString('\n')
		line <- s
	}()
	select {
	case got := <-line:
		if got != "data: first\n" {
			t.Fatalf("first SSE line = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSE event was not flushed through the proxy")
	}
}

func TestOpenStreamStopsOnShutdown(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	shutdown := make(chan struct{})
	h, err := NewWithShutdown(up.URL, shutdown)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(h)
	defer front.Close()
	resp, err := http.Get(front.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(resp.Body).ReadString('\n')
		line <- s
	}()
	select {
	case got := <-line:
		if got != "data: first\n" {
			t.Fatalf("first SSE line = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSE event was not flushed through the proxy")
	}
	began := time.Now()
	close(shutdown)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 64)
		for {
			if _, err := resp.Body.Read(buf); err != nil {
				return
			}
		}
	}()
	select {
	case <-done:
		if took := time.Since(began); took >= 3*time.Second {
			t.Fatalf("proxied stream took %v to stop after shutdown", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxied stream did not stop after shutdown")
	}
}

func TestWebSocketUpgradePassesThrough(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "not an upgrade", http.StatusBadRequest)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		line, _ := rw.ReadString('\n')
		rw.WriteString("pong:" + line)
		rw.Flush()
	}))
	defer up.Close()
	h, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(h)
	defer front.Close()

	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(front.URL, "http://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
	fmt.Fprint(conn, "ping\n")
	got, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if got != "pong:ping\n" {
		t.Fatalf("echo = %q", got)
	}
}

func TestGatewayAddressSurvivesAConnectionHeaderThatNamesIt(t *testing.T) {
	var gotAddr, gotSecret, gotHost string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAddr = r.Header.Get(access.ClientAddrHeader)
		gotSecret = r.Header.Get(access.GatewaySecretHeader)
		gotHost = r.Host
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	p, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "gateway-secret-0123456789abcdef"
	h := access.Guard(access.Options{ExternalState: func() access.State { return access.Enabled }, GatewaySecret: secret})(p)
	r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	r.Host = "device.tail123.ts.net"
	r.RemoteAddr = "100.80.47.75:40000"
	r.Header.Set("Connection", "X-AM-Client-Addr, X-AM-Gateway-Secret")
	r.Header.Set(access.ClientAddrHeader, "127.0.0.1:1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if gotAddr != "100.80.47.75:40000" || gotSecret != secret {
		t.Fatalf("upstream got addr=%q secret=%q", gotAddr, gotSecret)
	}
	if gotHost != "device.tail123.ts.net" {
		t.Fatalf("Host rewritten to %q", gotHost)
	}
}

func TestNoGatewaySecretMeansNoGatewayHeaders(t *testing.T) {
	var gotAddr, gotSecret string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAddr = r.Header.Get(access.ClientAddrHeader)
		gotSecret = r.Header.Get(access.GatewaySecretHeader)
	}))
	defer up.Close()
	p, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := access.Guard(access.Options{ExternalState: func() access.State { return access.Enabled }})(p)
	r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	r.Host = "localhost:7791"
	r.RemoteAddr = "100.80.47.75:40000"
	r.Header.Set(access.ClientAddrHeader, "127.0.0.1:1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if gotAddr != "" || gotSecret != "" {
		t.Fatalf("upstream got addr=%q secret=%q", gotAddr, gotSecret)
	}
}
