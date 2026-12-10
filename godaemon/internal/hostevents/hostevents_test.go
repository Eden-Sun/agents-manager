package hostevents

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('pm','/w/m','pm','m4p','t'), ('pl','/w/l','pl','local','t'), ('pd','/w/d','pd','m4p','t');
UPDATE projects SET deleted_at='t' WHERE id='pd';
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
 ('b2','pm','two','claude','t2','2026-01-02'), ('b1','pm','one','claude','t1','2026-01-01'),
 ('bgone','pm','gone','claude','t3','2026-01-03'), ('blocal','pl','loc','claude','t4','2026-01-01'),
 ('bdeadproj','pd','dp','claude','t5','2026-01-01');
UPDATE bots SET deleted_at='t' WHERE id='bgone';
`

type event struct {
	kind    string
	payload map[string]any
}

type fakeAuth struct {
	current bool
	err     error
	inside  bool
}

func (f *fakeAuth) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if f.err != nil || !f.current {
		return false, f.err
	}
	f.inside = true
	defer func() { f.inside = false }()
	return true, fn(ctx)
}

type fakeTools map[string]tools.HostTools

func (f fakeTools) Snapshot(host string) (tools.HostTools, bool) {
	ht, ok := f[host]
	return ht, ok
}

func fixture(t *testing.T) (*Deps, *fakeAuth, *[]event, *[]string) {
	t.Helper()
	_, conn := testdb.Fresh(t, seed)
	auth := &fakeAuth{current: true}
	var events []event
	var statuses []string
	errText := "ssh: refused"
	since := "2026-12-10T01:00:00.000Z"
	cli := "herdr 0.9.1"
	d := &Deps{
		Auth: auth,
		Status: func(host string) HostStatus {
			if host == "m4p" {
				return HostStatus{Name: "m4p", Connected: false, Error: &errText, DisconnectedSince: &since}
			}
			return HostStatus{Name: host, Connected: true}
		},
		Hosts: func() []HostStatus {
			return []HostStatus{{Name: "local", Connected: true}, {Name: "m4p", Error: &errText, DisconnectedSince: &since}}
		},
		LocalConnected:   func() bool { return true },
		DefaultConnected: func() bool { return false },
		Herdr: func(host string, connected bool, c *string) any {
			return map[string]any{"host": host, "connected": connected, "cli": c}
		},
		Tools: fakeTools{"m4p": {
			Tools:           map[string]tools.ToolInfo{"agy": {Installed: true}},
			Identities:      map[string]tools.IdentityInfo{"cc1": {Name: "cc1", Kind: "claude", Source: "config"}},
			ShellIdentities: []tools.Identity{{Name: "cc2", Kind: "claude"}, {Name: "co1", Kind: "codex", Host: "m4p", Env: map[string]string{"CODEX_HOME": "/h"}, Args: []string{"-x"}}},
			HerdrCLI:        &cli,
			CheckedAt:       "2026-12-10T00:00:00.000Z",
		}},
		DB: conn,
		Emit: func(_ context.Context, kind string, p map[string]any) {
			if !auth.inside {
				t.Errorf("%s emitted outside the fence gate", kind)
			}
			events = append(events, event{kind, p})
		},
		EmitBotStatus: func(_ context.Context, id string) {
			if !auth.inside {
				t.Errorf("bot_status %s emitted outside the fence gate", id)
			}
			statuses = append(statuses, id)
		},
	}
	return d, auth, &events, &statuses
}

func asJSON(t *testing.T, v any) map[string]any {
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

func TestHostChangedCarriesTheRustSnapshotThenDaemonStatusThenEveryLiveBot(t *testing.T) {
	d, _, events, statuses := fixture(t)
	if !d.EmitHostChanged(context.Background(), ports.HostFence{HostID: "m4p", Generation: 3}) {
		t.Fatal("a current fence publishes")
	}
	if len(*events) != 2 || (*events)[0].kind != "host_changed" || (*events)[1].kind != "daemon_status" {
		t.Fatalf("events = %+v", *events)
	}
	got := asJSON(t, (*events)[0].payload)
	want := map[string]any{
		"name": "m4p", "connected": false, "error": "ssh: refused", "disconnected_since": "2026-12-10T01:00:00.000Z",
		"herdr":            map[string]any{"host": "m4p", "connected": false, "cli": "herdr 0.9.1"},
		"tools":            map[string]any{"agy": map[string]any{"installed": true, "path": nil, "version": nil, "logged_in": nil}},
		"identities":       map[string]any{"cc1": map[string]any{"name": "cc1", "kind": "claude", "logged_in": nil, "reason": nil, "source": "config"}},
		"tools_checked_at": "2026-12-10T00:00:00.000Z",
	}
	shell := got["shell_identities"]
	delete(got, "shell_identities")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("host_changed =\n%v\nwant\n%v", got, want)
	}
	wantShell := []any{
		map[string]any{"name": "cc2", "kind": "claude", "env": map[string]any{}, "args": []any{}},
		map[string]any{"name": "co1", "kind": "codex", "host": "m4p", "env": map[string]any{"CODEX_HOME": "/h"}, "args": []any{"-x"}},
	}
	if !reflect.DeepEqual(shell, wantShell) {
		t.Fatalf("shell_identities must serialize like Rust IdentityCfg (host omitted when unset, env/args never null): %v", shell)
	}
	status := asJSON(t, (*events)[1].payload)
	hosts := status["hosts"].(map[string]any)
	if status["herdr_connected"] != true || status["default_connected"] != false || hosts["m4p"].(map[string]any)["error"] != "ssh: refused" || hosts["local"].(map[string]any)["error"] != nil {
		t.Fatalf("daemon_status = %v", status)
	}
	if !reflect.DeepEqual(*statuses, []string{"b1", "b2"}) {
		t.Fatalf("bot_status for live bots on the host, by created_at: %v", *statuses)
	}
}

func TestAnUndetectedHostOmitsToolsAndOptionalSectionsAppearOnlyWhenPresent(t *testing.T) {
	d, _, events, _ := fixture(t)
	d.Baseline = func(host string) (any, bool) { return map[string]any{"stale": false}, host == "local" }
	d.LoginExpiry = func(host string) (any, bool) { return map[string]int64{"cc0": 1}, host == "local" }
	d.ToolsJSON = func(string, map[string]tools.ToolInfo) any { t.Error("no tools for an undetected host"); return nil }
	d.EmitHostChanged(context.Background(), ports.HostFence{HostID: "local"})
	got := asJSON(t, (*events)[0].payload)
	for _, k := range []string{"tools", "identities", "shell_identities", "tools_checked_at"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s must be absent when tools were never detected", k)
		}
	}
	if got["baseline"] == nil || got["claude_login_expires_at"] == nil || got["error"] != nil {
		t.Fatalf("payload = %v", got)
	}
	d.Baseline = func(string) (any, bool) { return nil, false }
	d.LoginExpiry = func(string) (any, bool) { return nil, false }
	got = d.HostChangedPayload("local")
	if _, ok := got["baseline"]; ok {
		t.Error("absent baseline must not appear")
	}
	if _, ok := got["claude_login_expires_at"]; ok {
		t.Error("absent login expiry must not appear")
	}
}

func TestDecoratorsReplaceThePlainToolsAndIdentities(t *testing.T) {
	d, _, _, _ := fixture(t)
	d.ToolsJSON = func(host string, _ map[string]tools.ToolInfo) any { return "tools@" + host }
	d.IdentitiesJSON = func(host string, _ map[string]tools.IdentityInfo) any { return "ids@" + host }
	got := d.HostChangedPayload("m4p")
	if got["tools"] != "tools@m4p" || got["identities"] != "ids@m4p" {
		t.Fatalf("payload = %v", got)
	}
}

func TestASupersededFenceEmitsNothing(t *testing.T) {
	for name, auth := range map[string]*fakeAuth{"stale": {current: false}, "error": {current: true, err: errors.New("gone")}} {
		d, _, events, statuses := fixture(t)
		d.Auth = auth
		if d.EmitHostChanged(context.Background(), ports.HostFence{HostID: "m4p"}) {
			t.Errorf("%s: a superseded fence must not publish", name)
		}
		if len(*events) != 0 || len(*statuses) != 0 {
			t.Errorf("%s: emitted %v %v", name, *events, *statuses)
		}
	}
}

func TestLiveBotsSQLMatchesRustVerbatim(t *testing.T) {
	raw, err := os.ReadFile("../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	i := strings.Index(src, "pub async fn live_bots_on_host")
	if i < 0 {
		t.Fatal("live_bots_on_host is gone from db.rs")
	}
	m := regexp.MustCompile(`(?s)query_as::<_, Bot>\(\s*"(.*?)"`).FindStringSubmatch(src[i:])
	if m == nil {
		t.Fatal("cannot find the live_bots_on_host SQL")
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	rust := strings.Replace(norm(m[1]), "SELECT b.*", "SELECT b.id", 1)
	if rust != norm(sqlLiveBotsOnHost) {
		t.Fatalf("Go:   %s\nRust: %s", norm(sqlLiveBotsOnHost), rust)
	}
}
