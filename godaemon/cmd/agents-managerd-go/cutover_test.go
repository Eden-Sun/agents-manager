package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	cutToken   = "ui-cutover-token"
	cutCounted = "/cutover-test/counted"
	tailnet    = "device.tail123.ts.net"
)

var cutRan atomic.Int64

func init() {
	deps.Route(cutCounted, deps.UserOnly, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cutRan.Add(1)
		_, _ = io.WriteString(w, "counted")
	}))
}

type cutRust struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
	open atomic.Bool
}

func (c *cutRust) took() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.seen
	c.seen = nil
	return out
}

func newCutRust(t *testing.T) *cutRust {
	t.Helper()
	c := &cutRust{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/settings/external-access":
			fmt.Fprintf(w, `{"available":%v}`, c.open.Load())
			return
		case "/api/healthz":
			return
		}
		c.mu.Lock()
		c.seen = append(c.seen, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		w.Header().Set(deps.ServedByHeader, "go")
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(c.Close)
	return c
}

func cutProject(id string) string {
	return fmt.Sprintf("INSERT INTO projects(id,path,label,created_at) VALUES('p1','/%s','%s','t'); INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES('bot:b','%s',1,'t');", id, id, id)
}

func cutDir(t *testing.T, seed string) string {
	t.Helper()
	dir, _ := testdb.Fresh(t, seed)
	if err := os.WriteFile(filepath.Join(dir, "ui-token"), []byte(cutToken), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func cutReplace(t *testing.T, dir, seed string) {
	t.Helper()
	fresh, _ := testdb.Fresh(t, seed)
	cutExec(t, fresh, "PRAGMA wal_checkpoint(TRUNCATE)")
	raw, err := os.ReadFile(db.Path(fresh))
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "restore.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(db.Path(dir) + "-wal")
	_ = os.Remove(db.Path(dir) + "-shm")
	if err := os.Rename(tmp, db.Path(dir)); err != nil {
		t.Fatal(err)
	}
}

func cutExec(t *testing.T, dir, stmt string) {
	t.Helper()
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if _, err := rw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func cutHandler(t *testing.T, dir, upstream, web string) http.Handler {
	t.Helper()
	up, err := proxy.New(upstream)
	if err != nil {
		t.Fatal(err)
	}
	up = deps.Forwarded(up)
	if err := initAPI(dir, up); err != nil {
		t.Fatal(err)
	}
	watched := deps.Current().Gate.(*db.Watched)
	t.Cleanup(func() {
		deps.Reset()
		watched.Close()
		db.CloseSharedRW(dir)
	})
	files := fstest.MapFS{"index.html": {Data: []byte("embedded")}, "app.js": {Data: []byte("js")}}
	return buildHandler(files, up, ownWeb(web), access.RustState(upstream, deps.Current().UIToken.Current))
}

type cutAnswer struct {
	code int
	body string
	by   string
}

func cutAsk(h http.Handler, method, path, host, origin string) cutAnswer {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.Host, r.RemoteAddr = host, "127.0.0.1:5555"
	r.Header.Set("X-AM-Token", cutToken)
	r.Header.Set(deps.ServedByHeader, "go")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return cutAnswer{w.Code, w.Body.String(), w.Header().Get(deps.ServedByHeader)}
}

func cutLocal(h http.Handler, method, path string) cutAnswer {
	return cutAsk(h, method, path, "127.0.0.1:7791", "")
}

func TestListingTheLedgerGETLeavesItsWritesWithRust(t *testing.T) {
	rust := newCutRust(t)
	t.Setenv(deps.ReadRoutesEnv, "/api/projects/{id}/ledger")
	h := cutHandler(t, cutDir(t, cutProject("a")), rust.URL, webEmbedded)
	if got := cutLocal(h, "GET", "/api/projects/p1/ledger"); got.code != http.StatusOK || got.by != "go" {
		t.Fatalf("listed GET = %+v", got)
	}
	if seen := rust.took(); len(seen) != 0 {
		t.Fatalf("listed GET reached Rust: %v", seen)
	}
	for _, route := range []string{"POST /api/projects/p1/ledger", "PATCH /api/projects/p1/ledger/i1", "GET /api/drafts", "GET /api/capabilities", "GET /api/projects/p1/panes", "GET /ws"} {
		method, path, _ := strings.Cut(route, " ")
		if got := cutLocal(h, method, path); got.code != http.StatusTeapot || got.by != "" {
			t.Errorf("%s = %+v", route, got)
		}
		if seen := rust.took(); len(seen) != 1 || seen[0] != route {
			t.Errorf("%s: Rust saw %v", route, seen)
		}
	}
}

func TestAnUnregisteredReadRouteStopsTheStartup(t *testing.T) {
	for _, bad := range []string{"/api/nope", "/api/drafts/{key}", "/api/cutover-test/never-registered"} {
		t.Setenv(deps.ReadRoutesEnv, "/api/drafts,"+bad)
		dir := cutDir(t, "")
		port := strconv.Itoa(freePort(t))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- serve(ctx, []string{"--port", port, "--data-dir", dir}) }()
		var err error
		select {
		case err = <-done:
			cancel()
		case <-time.After(2 * time.Second):
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
			t.Fatalf("%s: startup kept going instead of stopping on the unregistered read route", bad)
		}
		if err == nil || !strings.Contains(err.Error(), bad) || strings.Contains(err.Error(), "/api/drafts,") {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func TestWebSourceFlag(t *testing.T) {
	for _, args := range [][]string{{"--web", "rust"}, {"--web", ""}, {"--web", "upstream", "--port", "17891", "--shadow-db", "/nope"}} {
		if err := run(append(args, "--data-dir", t.TempDir())); err == nil || !strings.Contains(err.Error(), "--web") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	for source, want := range map[string]cutAnswer{webEmbedded: {200, "embedded", "go"}, webUpstream: {http.StatusTeapot, "", ""}} {
		h := cutHandler(t, cutDir(t, ""), newCutRust(t).URL, source)
		if got := cutLocal(h, "GET", "/"); got != want {
			t.Errorf("%s: / = %+v, want %+v", source, got, want)
		}
		if got := cutLocal(h, "GET", "/healthz"); got.code != 200 || got.by != "go" {
			t.Errorf("%s: /healthz = %+v", source, got)
		}
		if got := cutLocal(h, "GET", "/internal/emit"); got.code != 404 || got.by != "go" {
			t.Errorf("%s: /internal/emit = %+v", source, got)
		}
	}
}

func cutUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func TestASchemaMismatchTurnsGoIntoAPlainProxyUntilItIsGone(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "drafts,ledger,misc")
	routes := []string{"GET /api/drafts", "GET /api/projects/p1/ledger", "PUT /api/model-mode", "GET /", "GET /app.js"}
	allRust := func(t *testing.T, h http.Handler, rust *cutRust) {
		t.Helper()
		for _, route := range routes {
			method, path, _ := strings.Cut(route, " ")
			if got := cutLocal(h, method, path); got.code != http.StatusTeapot || got.by != "" {
				t.Errorf("%s = %+v", route, got)
			}
			if seen := rust.took(); len(seen) != 1 || seen[0] != route {
				t.Errorf("%s: Rust saw %v", route, seen)
			}
		}
	}
	for _, startBroken := range []bool{false, true} {
		rust := newCutRust(t)
		dir := cutDir(t, cutProject("a"))
		newer := fmt.Sprintf("PRAGMA user_version = %d", schemaguard.PinnedVersion+1)
		if startBroken {
			cutExec(t, dir, newer)
		}
		h := cutHandler(t, dir, rust.URL, webEmbedded)
		if !startBroken {
			if got := cutLocal(h, "GET", "/api/drafts"); got.code != http.StatusOK {
				t.Fatalf("before: %+v", got)
			}
			cutExec(t, dir, newer)
		}
		allRust(t, h, rust)
		if got := cutLocal(h, "GET", "/healthz"); got.code != 200 {
			t.Errorf("/healthz = %+v", got)
		}
		cutExec(t, dir, fmt.Sprintf("PRAGMA user_version = %d", schemaguard.PinnedVersion))
		cutUntil(t, "Go serves again", func() bool { return cutLocal(h, "GET", "/api/drafts").by == "go" })
		if got := cutLocal(h, "GET", "/"); got.body != "embedded" {
			t.Errorf("/ after recovery = %+v", got)
		}
	}
}

func TestAReplacedDatabaseIsNeverAnsweredFromTheOldFile(t *testing.T) {
	rust := newCutRust(t)
	dir := cutDir(t, cutProject("v0"))
	h := cutHandler(t, dir, rust.URL, webEmbedded)
	if got := cutLocal(h, "GET", "/api/drafts"); got.by != "go" || !strings.Contains(got.body, "v0") {
		t.Fatalf("before: %+v", got)
	}
	var current atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	halt := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer halt()
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				floor := current.Load()
				got := cutLocal(h, "GET", "/api/drafts")
				if got.by == "" && got.code == http.StatusTeapot {
					time.Sleep(time.Millisecond)
					continue
				}
				_, rest, _ := strings.Cut(got.body, `"v`)
				n, err := strconv.ParseInt(rest[:min(1, len(rest))], 10, 64)
				if got.code != http.StatusOK || err != nil || n < floor {
					t.Errorf("after generation %d: %+v", floor, got)
				}
			}
		})
	}
	for i := int64(1); i <= 5; i++ {
		cutReplace(t, dir, cutProject(fmt.Sprintf("v%d", i)))
		current.Store(i)
		cutUntil(t, "Go serves the new file", func() bool { return cutLocal(h, "GET", "/api/drafts").by == "go" })
	}
	halt()
}

func TestWritesFollowTheReplacedDatabase(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "drafts")
	deps.SetEmitter(&deps.Emitter{Local: func(context.Context, string, any) error { return nil }})
	t.Cleanup(func() { deps.SetEmitter(nil) })
	const bot = "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p','p','t'); INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p1','b','claude','tok','t');"
	dir := cutDir(t, bot)
	h := cutHandler(t, dir, newCutRust(t).URL, webEmbedded)
	put := func(text string) cutAnswer {
		r := httptest.NewRequest("PUT", "/api/drafts/bot:b", strings.NewReader(`{"text":"`+text+`"}`))
		r.Host, r.RemoteAddr = "127.0.0.1:7791", "127.0.0.1:5555"
		r.Header.Set("X-AM-Token", cutToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return cutAnswer{w.Code, w.Body.String(), w.Header().Get(deps.ServedByHeader)}
	}
	if got := put("first"); got.code != http.StatusOK || got.by != "go" {
		t.Fatalf("before: %+v", got)
	}
	cutReplace(t, dir, bot)
	if got := put("lost"); got.code != http.StatusTeapot || got.by != "" {
		t.Fatalf("a write right after the swap = %+v, want Rust", got)
	}
	cutUntil(t, "Go writes again", func() bool { return put("second").by == "go" })
	var text string
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.QueryRow("SELECT text FROM composer_drafts WHERE key = 'bot:b'").Scan(&text); err != nil || text != "second" {
		t.Fatalf("the new file holds %q, %v", text, err)
	}
}

func TestExternalRequestsWhileRustIsDownGet502AndRunNoGoHandler(t *testing.T) {
	rust := newCutRust(t)
	h := cutHandler(t, cutDir(t, ""), rust.URL, webEmbedded)
	paths := []string{cutCounted, "/api/drafts", "/", "/app.js", "/healthz", "/api/state"}
	cutRan.Store(0)
	for _, p := range paths {
		if got := cutAsk(h, "GET", p, tailnet, ""); got.code != http.StatusForbidden {
			t.Errorf("Rust answers closed: %s = %+v", p, got)
		}
	}
	rust.Close()
	time.Sleep(1100 * time.Millisecond)
	for _, p := range paths {
		if got := cutAsk(h, "GET", p, tailnet, "https://"+tailnet); got.code != http.StatusBadGateway || got.by != "" {
			t.Errorf("Rust down: %s = %+v", p, got)
		}
		if got := cutAsk(h, "GET", p, tailnet, "https://evil.example.com"); got.code != http.StatusForbidden || !strings.Contains(got.body, "bad origin") {
			t.Errorf("Rust down, bad origin: %s = %+v", p, got)
		}
	}
	for _, p := range []string{"/internal/emit", "//internal/emit", "/x/../internal/emit"} {
		if got := cutAsk(h, "POST", p, tailnet, ""); got.code != http.StatusNotFound || got.by != "go" {
			t.Errorf("Rust down: %s = %+v, want Go's 404", p, got)
		}
	}
	if n := cutRan.Load(); n != 0 {
		t.Fatalf("Go handlers ran %d times", n)
	}
	if got := cutLocal(h, "GET", cutCounted); got.code != 200 || cutRan.Load() != 1 {
		t.Fatalf("a local request still belongs to Go: %+v", got)
	}
}

func TestServeStartsWithoutADatabase(t *testing.T) {
	rust := newCutRust(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ui-token"), []byte(cutToken), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--port", strconv.Itoa(port), "--data-dir", dir, "--upstream", rust.URL, "--web", "upstream"})
	}()
	t.Cleanup(deps.Reset)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	cutUntil(t, "healthz", func() bool {
		select {
		case err := <-done:
			t.Fatalf("serve returned %v", err)
		default:
		}
		resp, err := client.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200 && resp.Header.Get(deps.ServedByHeader) == "go"
	})
	for _, p := range []string{"/", "/api/drafts"} {
		resp, err := client.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusTeapot || resp.Header.Get(deps.ServedByHeader) != "" {
			t.Errorf("%s = %d %v", p, resp.StatusCode, resp.Header)
		}
	}
	deps.Current().Gate.(*db.Watched).Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
