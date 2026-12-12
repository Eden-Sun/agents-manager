package hostwire

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h27Log struct{ kinds []string }

func h27Fixture(t *testing.T) (*hostauth.Manager, *tools.Cache, HostChanges, *[]map[string]any, *h27Log) {
	t.Helper()
	auth := hostauth.New("/home/me", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am-remote"}})
	cache := tools.NewCache()
	var payloads []map[string]any
	log := &h27Log{}
	h := HostChanges{
		Auth:  auth,
		Conns: conns{hosts.LocalHost: mgr.Status{Connected: true}, "gpu": {Error: "down", DisconnectedSince: "2026-12-10T00:00:00Z"}},
		Tools: cache,
		Emit: func(_ context.Context, kind string, payload any) error {
			log.kinds = append(log.kinds, kind)
			if m, ok := payload.(map[string]any); ok {
				payloads = append(payloads, m)
			}
			return nil
		},
	}
	return auth, cache, h, &payloads, log
}

func h27Asjson(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestH27HostChangedIsFollowedByDaemonStatusAndEachLiveBotInOrderWithRustShellIdentities(t *testing.T) {
	auth, cache, h, payloads, log := h27Fixture(t)
	ctx := context.Background()
	fence, err := auth.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	cache.Publish(ctx, auth, "gpu", tools.HostTools{
		Tools:           map[string]tools.ToolInfo{"agy": {Installed: true}},
		Identities:      map[string]tools.IdentityInfo{"cc1": {Name: "cc1", Kind: "claude", Source: "config"}},
		ShellIdentities: []tools.Identity{{Name: "cc2", Kind: "claude"}, {Name: "co1", Kind: "codex", Host: "gpu", Env: map[string]string{"CODEX_HOME": "/h"}, Args: []string{"-x"}}},
		CheckedAt:       "2026-12-10T00:00:00.000Z",
	}, *fence)
	h.DaemonStatus = func(context.Context) { log.kinds = append(log.kinds, "daemon_status") }
	h.LiveBots = func(_ context.Context, host string) ([]string, error) {
		if host != "gpu" {
			t.Errorf("live bots asked for %q, want gpu", host)
		}
		return []string{"b1", "b2"}, nil
	}
	h.BotStatus = func(_ context.Context, id string) { log.kinds = append(log.kinds, "bot_status:"+id) }
	if !h.Publish(ctx, *fence) {
		t.Fatal("a current fence publishes")
	}
	want := []string{"host_changed", "daemon_status", "bot_status:b1", "bot_status:b2"}
	if !reflect.DeepEqual(log.kinds, want) {
		t.Fatalf("emit order = %v, want %v", log.kinds, want)
	}
	got := h27Asjson(t, (*payloads)[0])
	shell := got["shell_identities"]
	wantShell := []any{
		map[string]any{"name": "cc2", "kind": "claude", "env": map[string]any{}, "args": []any{}},
		map[string]any{"name": "co1", "kind": "codex", "host": "gpu", "env": map[string]any{"CODEX_HOME": "/h"}, "args": []any{"-x"}},
	}
	if !reflect.DeepEqual(shell, wantShell) {
		t.Fatalf("shell_identities must serialize like Rust IdentityCfg (host omitted when unset, env/args never null): %v", shell)
	}
}

func TestH27AnUndetectedHostOmitsToolsAndOptionalSectionsAppearOnlyWhenPresent(t *testing.T) {
	auth, _, h, payloads, _ := h27Fixture(t)
	ctx := context.Background()
	fence, err := auth.Fence(ctx, hosts.LocalHost)
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	h.Baseline = func(host string) (any, bool) { return map[string]any{"stale": false}, host == hosts.LocalHost }
	h.ClaudeExpiry = func(host string) (any, bool) { return map[string]int64{"cc0": 1}, host == hosts.LocalHost }
	h.ToolsJSON = func(string, map[string]tools.ToolInfo) any {
		t.Error("no tools are rendered for an undetected host")
		return nil
	}
	if !h.Publish(ctx, *fence) {
		t.Fatal("a current fence publishes")
	}
	got := h27Asjson(t, (*payloads)[0])
	for _, k := range []string{"tools", "identities", "shell_identities", "tools_checked_at"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s must be absent when tools were never detected", k)
		}
	}
	if got["baseline"] == nil || got["claude_login_expires_at"] == nil {
		t.Fatalf("present optional sections must appear: %v", got)
	}
	if got["error"] != nil {
		t.Fatalf("a connected local host has no error: %v", got["error"])
	}
	h.Baseline = func(string) (any, bool) { return nil, false }
	h.ClaudeExpiry = func(string) (any, bool) { return nil, false }
	got = h27Asjson(t, h.View(hosts.LocalHost))
	if _, ok := got["baseline"]; ok {
		t.Error("an absent baseline must not appear")
	}
	if _, ok := got["claude_login_expires_at"]; ok {
		t.Error("an absent login expiry must not appear")
	}
}

func TestH27DecoratorsReplaceThePlainToolsAndIdentities(t *testing.T) {
	auth, cache, h, payloads, _ := h27Fixture(t)
	ctx := context.Background()
	fence, err := auth.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	cache.Publish(ctx, auth, "gpu", tools.HostTools{
		Tools:      map[string]tools.ToolInfo{"agy": {Installed: true}},
		Identities: map[string]tools.IdentityInfo{"cc1": {Name: "cc1", Kind: "claude"}},
		CheckedAt:  "t",
	}, *fence)
	h.ToolsJSON = func(host string, _ map[string]tools.ToolInfo) any { return "tools@" + host }
	h.Identities = func(host string, _ map[string]tools.IdentityInfo) any { return "ids@" + host }
	if !h.Publish(ctx, *fence) {
		t.Fatal("a current fence publishes")
	}
	got := (*payloads)[0]
	if got["tools"] != "tools@gpu" || got["identities"] != "ids@gpu" {
		t.Fatalf("payload = %v", got)
	}
}
