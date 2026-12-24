package runwire

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type toolsView map[string]tools.HostTools

func (v toolsView) Snapshot(host string) (tools.HostTools, bool) {
	ht, ok := v[host]
	return ht, ok
}

func testTools() Tools {
	path, no := "/opt/agy", false
	view := toolsView{"local": tools.HostTools{
		Tools:           map[string]tools.ToolInfo{"agy": {Installed: true, Path: &path}, "grok": {Installed: true}},
		Identities:      map[string]tools.IdentityInfo{"ag1": {Name: "ag1", Kind: "agy", LoggedIn: &no}, "ag2": {Name: "ag2", Kind: "agy"}},
		ShellIdentities: []tools.Identity{{Name: "sh1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.sh1"}}},
	}}
	cfg := func() []tools.Identity {
		return []tools.Identity{{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/ag1"}}}
	}
	return Tools{View: view, Config: cfg, Homes: hostauth.New("/home/u", hostauth.Hooks{})}
}

func TestToolsAdapterReadsTheDetectionCacheLikeRust(t *testing.T) {
	a := testTools()
	if p, ok := a.CachedPath(ctx, "local", "agy"); !ok || p != "/opt/agy" {
		t.Fatalf("agy path = %q %v", p, ok)
	}
	if _, ok := a.CachedPath(ctx, "local", "grok"); ok {
		t.Fatal("a tool without a path is not cached")
	}
	if _, ok := a.CachedPath(ctx, "ghost", "agy"); ok {
		t.Fatal("an undetected host has no path")
	}
	names := map[string]string{}
	for _, idn := range a.Identities(ctx, "local") {
		names[idn.Name] = idn.Kind
	}
	if names["ag1"] != "agy" || names["sh1"] != "claude" || names["ag0"] != "agy" {
		t.Fatalf("identities = %v", names)
	}
	if !a.LoggedOut("local", "ag1") || a.LoggedOut("local", "ag2") || a.LoggedOut("local", "nope") || a.LoggedOut("ghost", "ag1") {
		t.Fatal("only an explicit logged_in=false counts as logged out")
	}
	ref, ok := a.Identity(ctx, "local", "ag1")
	if !ok || ref.Kind != "agy" || ref.Env["HOME"] != "~/ag1" {
		t.Fatalf("identity = %+v %v", ref, ok)
	}
	if bare, ok := a.Identity(ctx, "local", "agy"); !ok || bare.Kind != "agy" {
		t.Fatal("the bare agy name resolves to the default account")
	}
	if _, ok := a.Identity(ctx, "local", "missing"); ok {
		t.Fatal("unknown identity")
	}
	if home, err := a.HostHome(ctx, "local"); err != nil || home != "/home/u" {
		t.Fatalf("home = %q %v", home, err)
	}
	if _, err := a.HostHome(ctx, "ghost"); err == nil {
		t.Fatal("an unknown host has no home")
	}
	if got := a.RelayIdentities(ctx, "local"); len(got) != len(names) {
		t.Fatalf("relay identities = %v", got)
	}
}

func TestTheDefaultAgyAccountCountsAsLoggedOutWhenTheToolIs(t *testing.T) {
	a := testTools()
	if a.LoggedOut("local", "ag0") {
		t.Fatal("an unknown login state is not logged out")
	}
	no := false
	view := a.View.(toolsView)
	agy := view["local"].Tools["agy"]
	agy.LoggedIn = &no
	view["local"].Tools["agy"] = agy
	if !a.LoggedOut("local", "ag0") {
		t.Fatal("the built-in default account follows the tool's login state")
	}
	if a.LoggedOut("local", "ag2") || a.LoggedOut("local", "nope") {
		t.Fatal("a named identity keeps its own state")
	}
}

func TestKindPrefsReadTheShadowPrefsTables(t *testing.T) {
	core, raw := shadow(t)
	if _, err := raw.Exec("INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('local','agy',1,'t'),('local','codex',0,'t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO identity_prefs (host, kind, identity, disabled, updated_at) VALUES ('local','grok','@default',1,'t')"); err != nil {
		t.Fatal(err)
	}
	p := KindPrefs{Store: core}
	if !p.KindDisabled(ctx, "local", "agy") || p.KindDisabled(ctx, "local", "codex") || p.KindDisabled(ctx, "r1", "agy") {
		t.Fatal("kind_prefs projection")
	}
	if !p.IdentityDisabled(ctx, "local", "grok", "@default") || p.IdentityDisabled(ctx, "local", "grok", "g1") {
		t.Fatal("identity_prefs projection")
	}
}

type notifyLog struct {
	events  []string
	pushes  []string
	flushed []string
	cleared []string
}

func (n *notifyLog) Emit(_ context.Context, kind string, payload any) error {
	n.events = append(n.events, kind+":"+payload.(map[string]any)["mode"].(string))
	return nil
}

func (n *notifyLog) SpawnAgyKickstartPush(_ context.Context, title, _, tag string) {
	n.pushes = append(n.pushes, title+"|"+tag)
}

func (n *notifyLog) SpawnLoginExpiryPush(_ context.Context, host, account, stage string, _ int64) {
	n.pushes = append(n.pushes, host+"|"+account+"|"+stage)
}

func (n *notifyLog) ClearLoginExpiry(host, account string) {
	n.cleared = append(n.cleared, host+"|"+account)
}

func TestKickAndExpiryNotifiersForwardToTheBusAndPush(t *testing.T) {
	log := &notifyLog{}
	k := KickNotify{Events: log, Pusher: log, Flush: func(bot string) { log.flushed = append(log.flushed, bot) }}
	k.Emit(ctx, map[string]any{"mode": "failed"})
	k.Push(ctx, "AGY 7d 額度已重置", "body", "tag-1")
	k.FlushQueued("bot-1")
	e := LoginExpiryPush{Push: log, Cleared: log}
	e.Spawn(ctx, "local", "me@x", "soon", 1)
	e.Clear(ctx, "local", "me@x")
	if len(log.events) != 1 || log.events[0] != "agy_kickstart:failed" {
		t.Fatalf("events = %v", log.events)
	}
	if len(log.pushes) != 2 || log.pushes[0] != "AGY 7d 額度已重置|tag-1" || log.pushes[1] != "local|me@x|soon" {
		t.Fatalf("pushes = %v", log.pushes)
	}
	if len(log.flushed) != 1 || log.flushed[0] != "bot-1" || len(log.cleared) != 1 || log.cleared[0] != "local|me@x" {
		t.Fatalf("flushed=%v cleared=%v", log.flushed, log.cleared)
	}
}
