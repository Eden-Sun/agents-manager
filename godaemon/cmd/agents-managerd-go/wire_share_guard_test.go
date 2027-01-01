package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/portal"
)

type fakeFences struct{ home string }

func (fakeFences) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}
func (fakeFences) IsCurrent(context.Context, ports.HostFence) (bool, error) { return true, nil }
func (f fakeFences) Home(context.Context, ports.HostFence) (string, error)  { return f.home, nil }
func (fakeFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

type fencelessFences struct {
	fakeFences
	fences *atomic.Int64
}

func (f fencelessFences) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	f.fences.Add(1)
	return nil, errors.New("no fence for this host")
}

type fakeHostLinks struct{}

func (fakeHostLinks) Connected(string) bool    { return true }
func (fakeHostLinks) RemotePath(string) string { return "" }

type fakeBotLinks struct{}

func (fakeBotLinks) BotConnected(context.Context, string) (bool, error) { return true, nil }

func isNotWired(err error, what string) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.HTTPStatus() == http.StatusServiceUnavailable && lc.Body["reason"] == "not_wired" && lc.Body["what"] == what
}

func loopNamed(t *testing.T, c *core, name string) func(context.Context) {
	t.Helper()
	for _, l := range c.loops {
		if l.name == name {
			return l.run
		}
	}
	t.Fatalf("loop %s is not registered", name)
	return nil
}

func shareBotOn(t *testing.T, c *core, bot, project, host, ws string) string {
	t.Helper()
	wireExec(t, c, "INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES (?,?,?,?,'t')", project, ws, project, host)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,'claude','tok','t')", bot, project, bot)
	if err := sharecore.InsertShareBot(wireCtx, c.store, bot, sharecore.ProfileRestricted, ws); err != nil {
		t.Fatal(err)
	}
	tok, err := enableShare(wireCtx, c.store, bot)
	if err != nil || tok == nil {
		t.Fatal(err)
	}
	return *tok
}

func portalDo(c *core, method, path, body string) (int, string) {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	c.share.portal.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func notWiredBody(body, what string) bool {
	return strings.Contains(body, `"reason":"not_wired"`) && strings.Contains(body, `"what":"`+what+`"`)
}

func TestShareShadowModeNeverBindsThePortalEvenWithAValidListen(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
	if _, err := portal.CheckListen(listen, c.opts.port); err != nil {
		t.Fatalf("the listen address must be a valid one so only the mode can refuse it: %v", err)
	}
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{listen: &listen}, true }
	addr, err := portal.CheckListen(listen, c.opts.port)
	if err != nil {
		t.Fatal(err)
	}
	before := c.deny.Calls()
	if ln, err := c.outbound.listen(wireCtx, addr, true); err == nil {
		ln.Close()
		t.Fatal("shadow listener port must deny binding")
	}
	if c.deny.Calls() != before+1 {
		t.Fatal("shadow listener denial must be recorded")
	}
	var calls atomic.Int64
	bound := make(chan error, 1)
	c.outbound.listen = func(ctx context.Context, addr netip.AddrPort, _ bool) (net.Listener, error) {
		calls.Add(1)
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr.String())
		bound <- err
		return ln, err
	}
	ctx, cancel := context.WithCancel(wireCtx)
	done := make(chan struct{})
	go func() { defer close(done); c.sharePortalListener(ctx) }()
	select {
	case err := <-bound:
		if err != nil {
			t.Fatalf("control: listener could not bind: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("control: listener did not bind")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("control: listener did not stop")
	}
	if calls.Load() != 1 {
		t.Fatalf("control: bind calls = %d", calls.Load())
	}
	ctx, cancel = context.WithCancel(wireCtx)
	cancel()
	loopNamed(t, c, "share-portal-listener")(ctx)
	if calls.Load() != 1 {
		t.Fatalf("shadow loop tried to bind: %d calls", calls.Load()-1)
	}

}

func TestShareRemoteSiteNeedsEveryHostSourceAndTellsADefaultInstanceFromAMissingOne(t *testing.T) {
	c := shadowCore(t, nil)
	tok := shareBotOn(t, c, "rb", "pr", "m4p", "/home/test/shared-bots/rb")
	instance := func() (string, bool) { return "", false }
	wire := func(skip string) {
		c.share.sources = shareSources{botLinks: fakeBotLinks{}}
		if skip != "host authority" {
			c.share.sources.authority = fakeFences{home: "/home/test"}
		}
		if skip != "host links" {
			c.share.sources.links = fakeHostLinks{}
		}
		if skip != "share instance" {
			c.share.sources.instance = func() (string, bool) { return instance() }
		}
	}
	for _, missing := range []string{"host authority", "host links", "share instance"} {
		wire(missing)
		if site, err := admin.Resolve(wireCtx, c.share.site, "rb"); !errors.Is(err, admin.ErrNotWired) || !strings.Contains(err.Error(), missing) || site.Remote != nil {
			t.Fatalf("only %s missing: the remote site must be not_wired, got %+v %v", missing, site.Remote, err)
		}
		for _, p := range []string{"/s/" + tok + "/api/files", "/s/" + tok + "/api/files/a.txt"} {
			if code, body := portalDo(c, http.MethodGet, p, ""); code != http.StatusServiceUnavailable || !notWiredBody(body, "share host") {
				t.Fatalf("only %s missing: GET %s = %d %s", missing, p, code, body)
			}
		}
		if _, _, err := admin.ReserveRemoteShareBot(wireCtx, c.share.admin, "m4p", "nb", sharecore.ProfileRestricted, sharecore.ShareFolderIn{Kind: "new", Name: "x"}, false); !isNotWired(err, missing) {
			t.Fatalf("only %s missing: reserving a remote share bot must be 503 not_wired, got %v", missing, err)
		}
	}
	wire("")
	for _, profile := range []string{sharecore.ProfileRestricted, sharecore.ProfileTrusted} {
		before := c.deny.Calls()
		if _, _, err := admin.ReserveRemoteShareBot(wireCtx, c.share.admin, "m4p", "nb", profile, sharecore.ShareFolderIn{Kind: "new", Name: "x"}, false); !isNotWired(err, "share settings") {
			t.Fatalf("only share settings missing (%s): reserving a remote share bot must be 503 not_wired, got %v", profile, err)
		}
		if n := c.deny.Calls() - before; n != 0 {
			t.Fatalf("only share settings missing (%s): no remote probe may run before the settings check, got %d host execs", profile, n)
		}
	}
	fences := &atomic.Int64{}
	c.share.sources.authority = fencelessFences{fakeFences{home: "/home/test"}, fences}
	for _, profile := range []string{sharecore.ProfileRestricted, sharecore.ProfileTrusted} {
		before := c.deny.Calls()
		_, _, err := admin.ReserveRemoteShareBot(wireCtx, c.share.admin, "m4p", "nb", profile, sharecore.ShareFolderIn{Kind: "new", Name: "x"}, false)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "not_wired" || lc.Body["what"] != "share settings" {
			t.Fatalf("only share settings missing, host without a fence (%s): 503 not_wired share settings, got %v", profile, err)
		}
		if n, x := fences.Load(), c.deny.Calls()-before; n != 0 || x != 0 {
			t.Fatalf("only share settings missing (%s): no host lookup before the settings check, got %d fence reads, %d host execs", profile, n, x)
		}
	}
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{}, true }
	_, _, err := admin.ReserveRemoteShareBot(wireCtx, c.share.admin, "m4p", "nb", sharecore.ProfileTrusted, sharecore.ShareFolderIn{Kind: "new", Name: "x"}, false)
	if lc := (*ports.LcError)(nil); !errors.As(err, &lc) || lc.Body["reason"] != "share_host_unreachable" || fences.Load() != 1 {
		t.Fatalf("control: settings wired, a host without a fence is 409 share_host_unreachable after one fence read, got %v (%d reads)", err, fences.Load())
	}
	c.share.sources.authority = fakeFences{home: "/home/test"}
	before := c.deny.Calls()
	if _, _, err := admin.ReserveRemoteShareBot(wireCtx, c.share.admin, "m4p", "nb", sharecore.ProfileRestricted, sharecore.ShareFolderIn{Kind: "new", Name: "x"}, false); err == nil || isNotWired(err, "share settings") {
		t.Fatalf("settings wired: the restricted reservation goes on to the remote preflight, got %v", err)
	}
	if c.deny.Calls() == before {
		t.Fatal("control: with settings wired the restricted preflight reaches HostExec")
	}
	c.share.sources.settings = nil
	site, err := admin.Resolve(wireCtx, c.share.site, "rb")
	if err != nil || site.Remote == nil || site.Remote.Root != "/home/test/"+hosts.RemoteRootFor("", false) {
		t.Fatalf("a wired source that confirms the default instance resolves the default root: %+v %v", site.Remote, err)
	}
	instance = func() (string, bool) { return "blue", true }
	if site, err := admin.Resolve(wireCtx, c.share.site, "rb"); err != nil || site.Remote.Root != "/home/test/"+hosts.RemoteRootFor("blue", true) {
		t.Fatalf("a named instance must move the root: %+v %v", site.Remote, err)
	}
	if code, body := portalDo(c, http.MethodGet, "/s/"+tok+"/api/files", ""); code != http.StatusServiceUnavailable || strings.Contains(body, "not_wired") {
		t.Fatalf("every source wired: the shadow transport refuses ssh as plain unavailable, got %d %s", code, body)
	}
	if code, body := portalDo(c, http.MethodPost, "/s/"+tok+"/api/messages", `{"text":"hi","client_request_id":"c1"}`); code != http.StatusServiceUnavailable || !notWiredBody(body, "remote share quota") {
		t.Fatalf("a remote share bot has no quota meter in Go yet: %d %s", code, body)
	}
}

func TestShareLocalPortalNamesTheMissingBotLinksAndPromptSources(t *testing.T) {
	c := shadowCore(t, nil)
	ws := filepath.Join(c.shadowRoot, "ws-lb")
	tok := shareBotOn(t, c, "lb", "pl", "local", ws)
	c.share.sources.botLinks = nil
	if code, body := portalDo(c, http.MethodGet, "/s/"+tok+"/api/info", ""); code != http.StatusServiceUnavailable || !notWiredBody(body, "bot links") {
		t.Fatalf("info without bot links must be 503 not_wired, never a disconnected lamp: %d %s", code, body)
	}
	if code, body := portalDo(c, http.MethodGet, "/s/"+tok+"/api/messages", ""); code != http.StatusServiceUnavailable || !notWiredBody(body, "bot links") {
		t.Fatalf("messages without bot links: %d %s", code, body)
	}
	if code, body := portalDo(c, http.MethodGet, "/s/"+tok+"/api/events", ""); code != http.StatusServiceUnavailable || !notWiredBody(body, "bot links") {
		t.Fatalf("events without bot links: %d %s", code, body)
	}
	c.share.sources.botLinks = fakeBotLinks{}
	if code, body := portalDo(c, http.MethodGet, "/s/"+tok+"/api/info", ""); code != http.StatusOK || !strings.Contains(body, `"status":"offline"`) {
		t.Fatalf("info with bot links: %d %s", code, body)
	}
	send := `{"text":"hi","client_request_id":"c1"}`
	if runtime.GOOS == "windows" {
		if code, body := portalDo(c, http.MethodPost, "/s/"+tok+"/api/messages", send); code != http.StatusServiceUnavailable || !strings.Contains(body, "storage_unmeasured") {
			t.Fatalf("a sandbox that cannot be measured must refuse the send: %d %s", code, body)
		}
		t.Skip("share sandbox measurement does not exist on Windows, so no send can be accepted")
	}
	c.share.sources.prompts = nil
	if code, body := portalDo(c, http.MethodPost, "/s/"+tok+"/api/messages", send); code != http.StatusServiceUnavailable || !notWiredBody(body, "share prompts") {
		t.Fatalf("send without a prompt source: %d %s", code, body)
	}
	c.share.sources.prompts = latePrompt(func(context.Context, string, string, string, string) (ports.PromptOut, error) {
		return ports.PromptOut{MessageID: "m1", Delivery: "queued"}, nil
	})
	if code, body := portalDo(c, http.MethodPost, "/s/"+tok+"/api/messages", send); code != http.StatusOK || !strings.Contains(body, `"message_id":"m1"`) {
		t.Fatalf("send with a prompt source: %d %s", code, body)
	}
}

func TestShareBaseURLIsNotWiredUntilSettingsAreWiredThenFollowsRust(t *testing.T) {
	c := shadowCore(t, nil)
	c.share.sources.settings = nil
	if _, err := admin.BaseURL(wireCtx, c.share.admin); !isNotWired(err, "share settings") {
		t.Fatalf("no settings source: 503 not_wired, never 502, got %v", err)
	}
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{}, true }
	var lc *ports.LcError
	if _, err := admin.BaseURL(wireCtx, c.share.admin); !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusConflict {
		t.Fatalf("settings wired without a base url is Rust's 409 share_not_configured, got %v", err)
	}
	base := "https://share.example"
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{baseURL: &base}, true }
	if got, err := admin.BaseURL(wireCtx, c.share.admin); err != nil || got != base {
		t.Fatalf("%q %v", got, err)
	}
}

func TestShareAndPreviewShadowRunNeverWriteTheLiveDBNorReachTheRustUpstream(t *testing.T) {
	opts := shadowOptions(t)
	var rust atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rust.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	var outbound atomic.Int64
	savedRT := http.DefaultTransport
	http.DefaultTransport = roundTripFn(func(*http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, errors.New("shadow guard: outbound HTTP refused")
	})
	defer func() { http.DefaultTransport = savedRT }()
	before := dirSnapshot(t, opts.dataDir)
	listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
	base := "https://share.example"
	tokens := make(chan [2]string, 1)
	var wired atomic.Pointer[core]
	saved := afterBuild
	afterBuild = func(c *core) {
		wired.Store(c)
		local := shareBotOn(t, c, "lb", "pl", "local", filepath.Join(c.shadowRoot, "ws-lb"))
		remote := shareBotOn(t, c, "rb", "pr", "m4p", "/home/test/shared-bots/rb")
		tokens <- [2]string{local, remote}
		c.share.sources = shareSources{
			authority: fakeFences{home: "/home/test"},
			links:     fakeHostLinks{},
			instance:  func() (string, bool) { return "", false },
			botLinks:  fakeBotLinks{},
			settings:  func() (shareSettings, bool) { return shareSettings{baseURL: &base, listen: &listen}, true },
			prompts: latePrompt(func(context.Context, string, string, string, string) (ports.PromptOut, error) {
				return ports.PromptOut{MessageID: "m1"}, nil
			}),
			notifyFull: func(context.Context, string, uint64) error { return nil },
		}
		c.preview.sources.tunnels = &countingTunnels{}
	}
	defer func() { afterBuild = saved }()
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--port", strconv.Itoa(port), "--data-dir", opts.dataDir, "--shadow-db", opts.shadowDB, "--shadow-run"})
	}()
	var tok [2]string
	select {
	case tok = <-tokens:
	case err := <-done:
		cancel()
		t.Fatalf("serve stopped before wiring: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("serve never built the core")
	}
	c := wired.Load()
	for deadline := time.Now().Add(30 * time.Second); !c.state.Startup.IsReady(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("shadow-run never became ready")
		}
	}
	for _, tk := range tok {
		for _, p := range []string{"/api/info", "/api/messages", "/api/files", "/api/files/a.txt"} {
			portalDo(c, http.MethodGet, "/s/"+tk+p, "")
		}
		portalDo(c, http.MethodPost, "/s/"+tk+"/api/messages", `{"text":"hi","client_request_id":"c1"}`)
	}
	c.shareBudgetTick(ctx)
	admin.Resolve(ctx, c.share.site, "rb")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("serve did not stop")
	}
	if n, o := rust.Load(), outbound.Load(); n != 0 || o != 0 {
		t.Fatalf("the share and preview wiring reached out: %d Rust upstream hits, %d outbound HTTP requests", n, o)
	}
	if after := dirSnapshot(t, opts.dataDir); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the share and preview wiring touched the live data dir:\nbefore %v\nafter  %v", before, after)
	}
}

type roundTripFn func(*http.Request) (*http.Response, error)

func (f roundTripFn) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
