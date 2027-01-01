package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/portal"
)

var wireCtx = context.Background()

func wireExec(t *testing.T, c *core, q string, args ...any) {
	t.Helper()
	if err := c.store.Write(wireCtx, func(conn db.CoreConn) error {
		_, err := conn.ExecContext(wireCtx, q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharePortalUsesTheSameBotLocksBusAndStoreAsTheCore(t *testing.T) {
	c := shadowCore(t, nil)
	d := c.share.portalDeps
	if d.Locks != portal.Locks(c.state.BotLocks) {
		t.Fatal("the portal must lock bots with the daemon's BotLocks, the one the queue uses")
	}
	if d.Bus != portal.Bus(c.bus) || d.Store != c.store || c.share.portal == nil {
		t.Fatal("the portal must share the core's bus and shadow store")
	}
	if c.share.store.DB != c.store || c.share.site.Store.DB != c.store {
		t.Fatal("the share stores must be the core's single shadow store")
	}
}

func TestShareSiteResolvesALocalShareBotFromTheShadowDB(t *testing.T) {
	c := shadowCore(t, nil)
	ws := t.TempDir()
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1',?,'p','local','t')", ws)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t')")
	if err := c.share.store.InsertShareBot(wireCtx, "b1", "restricted", ws); err != nil {
		t.Fatal(err)
	}
	site, err := admin.Resolve(wireCtx, c.share.site, "b1")
	if err != nil || site.Local == nil || site.Local.Workspace != ws {
		t.Fatalf("%+v %v", site, err)
	}
	if site.Local.Outbox != filepath.Join(c.shadowRoot, "outbox", "b1") {
		t.Fatalf("the outbox must sit under the shadow root, got %q", site.Local.Outbox)
	}
	if _, err := admin.Resolve(wireCtx, c.share.site, "nope"); !errors.Is(err, admin.ErrNotShareBot) {
		t.Fatalf("%v", err)
	}
	c.share.sources.botLinks = nil
	if got, err := c.share.env.ShareStatus(wireCtx, "b1"); !errors.Is(err, admin.ErrNotWired) || got != "" {
		t.Fatalf("with no herdr link wired the lamp is not_wired, never disconnected: %q %v", got, err)
	}
	full, err := c.share.env.StorageFull(wireCtx, "b1")
	if runtime.GOOS == "windows" {
		if !errors.Is(err, sharecore.ErrUnavailable) || full {
			t.Fatalf("share sandbox measurement does not exist on Windows and must fail closed: %v %v", full, err)
		}
	} else if err != nil || full {
		t.Fatalf("%v %v", full, err)
	}
}

func TestSharePortalHandlerAnswersFromGo(t *testing.T) {
	c := shadowCore(t, nil)
	w := httptest.NewRecorder()
	c.share.portal.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/s/no-such-token/api/files", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("an unknown share token is 404 from the Go portal, got %d", w.Code)
	}
}

func TestShareTransportReachesTheShadowHostExecPortAndIsRefused(t *testing.T) {
	c := shadowCore(t, nil)
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	if _, err := c.share.conns.IO.Exec(wireCtx, fence, "true", nil, time.Second); err == nil {
		t.Fatal("shadow mode must refuse ssh")
	}
	if n := c.deny.Calls(); n != 1 {
		t.Fatalf("the call must reach the core's host exec port exactly once, got %d", n)
	}
	if _, err := c.share.conns.IO.Stream(wireCtx, fence, "true", nil); err == nil {
		t.Fatalf("%v", err)
	}
}

func TestShareAdaptersFailClosedUntilTheirSourcesAreWired(t *testing.T) {
	c := shadowCore(t, nil)
	step := func(name string, want int64, fn func()) {
		t.Helper()
		before := c.deny.Calls()
		fn()
		if got := c.deny.Calls() - before; got != want {
			t.Fatalf("%s reached the shadow ports %d times, want %d", name, got, want)
		}
	}
	step("host conn", 0, func() {
		if _, ok := c.share.conns.HostConn(wireCtx, "m4p"); ok {
			t.Error("no host authority yet: no conn")
		}
	})
	step("base url", 0, func() {
		_, err := admin.BaseURL(wireCtx, c.share.admin)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusConflict || lc.Body["reason"] != "share_not_configured" {
			t.Errorf("no base_url in [share] is Rust's 409 share_not_configured, got %v", err)
		}
	})
	step("share base url", 0, func() {
		if c.share.env.ShareBaseURL(wireCtx) != nil {
			t.Error("no base")
		}
	})
	step("unwired prompt", 0, func() {
		c.share.sources.prompts = nil
		if out := c.share.env.SendShareMessage(wireCtx, "b1", "hi", "share:c", "tok"); out.Kind != portal.SendNotWired {
			t.Errorf("an unwired prompt path must be not_wired, got %+v", out)
		}
	})
	name := "cc1"
	step("identity: source set to nil", 0, func() {
		c.share.sources.identities = nil
		env, err := admin.IdentityEnv(wireCtx, c.share.ids, &name)
		if err == nil || len(env) != 0 || !strings.Contains(err.Error(), "not_wired") {
			t.Errorf("a missing identity source must fail as not_wired, got env=%v err=%v", env, err)
		}
	})
	step("identity: not in the config is empty, as Rust's cage has it", 0, func() {
		c.share.sources.identities = shareIdentityEnv{c}
		env, err := admin.IdentityEnv(wireCtx, c.share.ids, &name)
		if err != nil || len(env) != 0 {
			t.Errorf("an identity that does not exist is an empty env with no error (Rust: 沒有＝空), got env=%v err=%v", env, err)
		}
	})
	step("identity: exists with an empty env", 0, func() {
		c.share.sources.identities = fixedIdentity{env: map[string]string{}, ok: true}
		env, err := admin.IdentityEnv(wireCtx, c.share.ids, &name)
		if err != nil || len(env) != 0 {
			t.Errorf("an existing identity with an empty env is empty and no error, got env=%v err=%v", env, err)
		}
	})
	before, beforeExec := c.deny.Calls(), c.deny.CallsFor("host exec")
	if got := admin.LatestOpus(wireCtx, c.share.models, nil); got != "opus" {
		t.Fatalf("latest opus = %q, want the opus alias", got)
	}
	if n := c.deny.Calls() - before; n != 1 {
		t.Fatalf("the models lookup must be refused exactly once, got %d", n)
	}
	if n := c.deny.CallsFor("host exec") - beforeExec; n != 1 {
		t.Fatalf("the first refused step is reading the local settings file (host exec), got %d", n)
	}
}

type fixedIdentity struct {
	env map[string]string
	ok  bool
}

func (f fixedIdentity) LocalIdentityEnv(string) (map[string]string, bool) { return f.env, f.ok }

func TestShareRemoveAllStaysInsideTheShadowRoot(t *testing.T) {
	c := shadowCore(t, nil)
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{outside, c.shadowRoot, "relative/x", c.shadowRoot + "/../x"} {
		if err := c.share.admin.RemoveAll(p); err == nil {
			t.Fatalf("%q must be refused", p)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("a folder outside the shadow root was removed")
	}
	inside := filepath.Join(c.shadowRoot, "made", "x")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.share.admin.RemoveAll(filepath.Join(c.shadowRoot, "made")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
}

func TestShareAndPreviewLoopsNeverBlockStartupAndJoinOnShutdown(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	want := []string{"preview-watcher", "share-budget-ticker", "share-outbox-keeper", "share-portal-listener"}
	var names []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W5" {
			names = append(names, l.name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Fatalf("W5 loops = %v", names)
	}
	var w5Steps []string
	for _, s := range c.recover {
		if strings.HasPrefix(s.name, "share") || strings.HasPrefix(s.name, "preview") || strings.Contains(s.name, "outbox") {
			w5Steps = append(w5Steps, s.name)
		}
	}
	if !slices.Equal(w5Steps, []string{"preview reconcile_all"}) {
		t.Fatalf("the outbox keeper must be a loop, never a startup step; W5 startup steps = %q", w5Steps)
	}
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return !slices.Contains(want, l.name) })
	block := make(chan struct{})
	c.share.keep.Kick = func(string) { <-block }
	started := make(chan struct{})
	go func() {
		c.start(wireCtx)
		close(started)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("startup waited on a background loop")
	}
	running := c.state.Background.Unfinished()
	for _, n := range []string{"preview-watcher", "share-budget-ticker", "share-portal-listener"} {
		if !slices.Contains(running, n) {
			t.Fatalf("%s is not running: %v", n, running)
		}
	}
	close(block)
	begin := time.Now()
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
	if time.Since(begin) > 30*time.Second {
		t.Fatal("the loops took longer than the shutdown budget to join")
	}
	if n := c.deny.Calls() - c.deny.CallsFor(previewLoopbackRefusal); n != 0 {
		t.Fatalf("the loops reached out %d times in shadow mode", n)
	}
	if n := c.deny.CallsFor(previewLoopbackRefusal); n != 1 {
		t.Fatalf("only the one startup preview loopback listener may be refused, got %d", n)
	}
}

func TestSharePromptsAndSettingsBindAfterAssembly(t *testing.T) {
	c := shadowCore(t, nil)
	c.share.sources.prompts = nil
	if out := c.share.env.SendShareMessage(wireCtx, "b", "text", "request", "token"); out.Kind != portal.SendNotWired {
		t.Fatal(out)
	}
	c.share.sources.prompts = latePrompt(func(_ context.Context, bot, text, request, token string) (ports.PromptOut, error) {
		if bot != "b" || text != "text" || request != "request" || token != "token" {
			t.Fatal(bot, text, request)
		}
		return ports.PromptOut{MessageID: "m"}, nil
	})
	if out := c.share.env.SendShareMessage(wireCtx, "b", "text", "request", "token"); out.Kind != portal.SendAccepted || out.MessageID != "m" {
		t.Fatal(out)
	}
	base := "https://share.example"
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{baseURL: &base}, true }
	if got := c.share.env.ShareBaseURL(wireCtx); got == nil || *got != base {
		t.Fatal(got)
	}
}

type latePrompt func(context.Context, string, string, string, string) (ports.PromptOut, error)

func (p latePrompt) PromptShare(ctx context.Context, bot, text, request, token string) (ports.PromptOut, error) {
	return p(ctx, bot, text, request, token)
}
