package main

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestWiredGrokProbeHonorsLoginAndDefaultIdentityAndRefusesShadow(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	h := c.rt.HerdrPort.(*shadow.ReplayHerdr)
	const host = hosts.LocalHost
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		t.Fatalf("local fence=%+v, err=%v", fence, err)
	}
	g := c.run.pollers.grok
	path := "/fake/grok"
	yes, no := true, false
	if !c.hosts.tools.Publish(ctx, c.hosts.auth, host, tools.HostTools{Tools: map[string]tools.ToolInfo{}}, *fence) {
		t.Fatal("could not initialize tool state")
	}
	wireExec(t, c, "INSERT INTO identity_prefs (host,kind,identity,disabled,updated_at) VALUES ('other-host','grok','@default',1,'2026-01-01')")
	for _, tc := range []struct {
		name     string
		loggedIn *bool
		disabled bool
	}{
		{"logged_out", &no, false}, {"unknown_login", nil, false}, {"disabled", &yes, true}, {"shadow", &yes, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wireExec(t, c, "DELETE FROM identity_prefs WHERE host='local' AND kind='grok' AND identity='@default'")
			if tc.disabled {
				wireExec(t, c, "INSERT INTO identity_prefs (host,kind,identity,disabled,updated_at) VALUES ('local','grok','@default',1,'2026-01-01')")
			}
			if !c.run.kindPrefs.IdentityDisabled(ctx, "other-host", "grok", "@default") {
				t.Fatal("other host preference disappeared")
			}
			if got := c.run.kindPrefs.IdentityDisabled(ctx, host, "grok", "@default"); got != tc.disabled {
				t.Fatalf("disabled=%v, want %v", got, tc.disabled)
			}
			if !c.hosts.tools.Update(ctx, c.hosts.auth, host, *fence, func(ht *tools.HostTools) bool {
				ht.Tools["grok"] = tools.ToolInfo{Installed: true, Path: &path, LoggedIn: tc.loggedIn}
				return true
			}) {
				t.Fatal("could not publish fake tool state")
			}
			before := len(h.Intents())
			ok, err := g.RefreshGrok(ctx, host)
			calls := h.Intents()[before:]
			if tc.name == "shadow" {
				if ok || err == nil || !strings.Contains(err.Error(), "replay has no herdr socket") || len(calls) != 1 || calls[0].Method != "probe_session.ensure" || calls[0].Host != host {
					t.Fatalf("shadow probe = %v, %v; intents = %+v", ok, err, calls)
				}
				return
			}
			if ok || err != nil || len(calls) != 0 {
				t.Fatalf("probe = %v, %v; intents = %+v", ok, err, calls)
			}
			due, err := g.RefreshGrokIfDue(ctx, host)
			if due != nil || err != nil || len(h.Intents()) != before {
				t.Fatalf("due probe = %v, %v; intents = %+v", due, err, h.Intents()[before:])
			}
		})
	}
}
