package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

func dirSnapshot(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s|%d|%d", p, info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

func TestShadowModeNeverOpensTheLiveDataDirNorReachesTheLiveUpstream(t *testing.T) {
	opts := shadowOptions(t)
	var upstreamHits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	before := dirSnapshot(t, opts.dataDir)
	deps.Reset()
	deps.SetEmitter(nil)
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--port", strconv.Itoa(port), "--data-dir", opts.dataDir, "--upstream", up.URL, "--shadow-db", opts.shadowDB})
	}()
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("shadow listener never came up: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	paths := []string{"/api/drafts/k", "/api/bots", "/api/settings/external-access", "/ws", "/no/such/route", "/a//b", "/api/x/../y"}
	for _, p := range routes.Patterns() {
		_, rest, ok := strings.Cut(p, " ")
		if !ok {
			rest = p
		}
		paths = append(paths, wildcard.ReplaceAllString(strings.TrimSuffix(rest, "{$}"), "x"))
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, p := range paths {
		for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			req, err := http.NewRequest(m, base+p, strings.NewReader(`{"text":"x"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", m, p, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if strings.HasPrefix(p, "/api/") && m != http.MethodGet && resp.StatusCode < http.StatusBadRequest {
				t.Errorf("%s %s = %d, want a refusal without the shadow UI token", m, p, resp.StatusCode)
			}
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := upstreamHits.Load(); n != 0 {
		t.Fatalf("shadow mode reached the live upstream %d times", n)
	}
	if deps.Current() != nil || deps.CanEmit() {
		t.Fatal("shadow mode must drop its API dependencies and emitter on shutdown")
	}
	if after := dirSnapshot(t, opts.dataDir); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("shadow mode touched the live data dir:\nbefore %v\nafter  %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatalf("shadow mode must not create the live ui-token: %v", err)
	}
}

func TestShadowHandlerRefusesWritesUntilRecoveryFinishesAndNeverForwards(t *testing.T) {
	deps.Configure(deps.Deps{Upstream: shadowReject(), Standalone: true})
	t.Cleanup(deps.Reset)
	web := fstest.MapFS{"index.html": {Data: []byte("<html>")}}
	ready := false
	h := shadowHandler(web, func() bool { return ready })
	do := func(method, path string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		req.Host = "127.0.0.1:7791"
		req.RemoteAddr = "127.0.0.1:40000"
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := do(http.MethodPost, "/api/drafts/k"); code != http.StatusServiceUnavailable || body != shadowStartingBody {
		t.Fatalf("write before ready = %d %s", code, body)
	}
	ready = true
	if code, body := do(http.MethodPost, "/api/drafts/k"); code != http.StatusServiceUnavailable || !strings.Contains(body, shadowNoUpstream) {
		t.Fatalf("unwired write after ready = %d %s", code, body)
	}
	if code, body := do(http.MethodGet, "/api/bots"); code != http.StatusNotFound || body != server.APIRouteNotFoundBody {
		t.Fatalf("unregistered read = %d %s", code, body)
	}
	if code, body := do(http.MethodGet, "/api/build-slots"); code != http.StatusServiceUnavailable || !strings.Contains(body, shadowNoUpstream) {
		t.Fatalf("shadow never reaches the build-slot probe = %d %s", code, body)
	}
	if code, _ := do(http.MethodGet, "/"); code != http.StatusOK {
		t.Fatalf("static index = %d", code)
	}
	if code, body := do(http.MethodGet, "/healthz"); code != http.StatusOK || !strings.Contains(body, `"impl":"go"`) {
		t.Fatalf("healthz = %d %s", code, body)
	}
	c, _, ui := shadowAPI(t)
	wired := shadowHandler(web, func() bool { return ready })
	ready = false
	if code, out := daemonCall(t, wired, http.MethodPut, "/api/drafts/bot:b1", ui, map[string]any{"text": "not yet"}); code != http.StatusServiceUnavailable || out["error"] != "starting" {
		t.Fatalf("wired write before recovery = %d %v", code, out)
	}
	var count int
	if err := c.conn.QueryRow("SELECT COUNT(*) FROM composer_drafts WHERE key = 'bot:b1'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("blocked write changed the database: count=%d err=%v", count, err)
	}
	ready = true
	if code, out := daemonCall(t, wired, http.MethodPut, "/api/drafts/bot:b1", ui, map[string]any{"text": "ready"}); code != http.StatusOK {
		t.Fatalf("wired write after recovery = %d %v", code, out)
	}
}
