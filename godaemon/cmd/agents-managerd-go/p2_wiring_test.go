package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var p2Groups = map[string][]string{
	"ai-text": {
		"POST /api/bots/{id}/voice/transcriptions",
		"POST /api/messages/{id}/translate",
		"POST /api/messages/{id}/translate-report",
		"POST /api/pending-questions/translate",
	},
	"ai-api": {
		"GET /api/claude-api/settings",
		"GET /api/claude-api/cap",
		"GET /api/claude-api/balance",
		"GET /api/openai-api/settings",
		"GET /api/openai-api/balance",
	},
	"core": {
		"DELETE /api/bots/{id}",
		"DELETE /api/projects/{id}",
		"PATCH /api/bots/{id}",
		"PATCH /api/projects/{id}",
		"POST /api/bots/{id}/abort",
		"POST /api/bots/{id}/compact",
		"POST /api/bots/{id}/interrupt",
		"POST /api/bots/{id}/keep-warm/skip",
		"POST /api/bots/{id}/keys",
		"POST /api/bots/{id}/member",
		"POST /api/bots/{id}/prompt",
		"POST /api/bots/{id}/recheck-status",
		"POST /api/bots/{id}/restart",
		"POST /api/bots/{id}/send-queued-now",
		"POST /api/bots/{id}/start",
		"POST /api/bots/{id}/stop",
		"POST /api/bots/{id}/suggestion/accept",
		"POST /api/bots/{id}/text",
		"POST /api/projects",
		"POST /api/projects/{id}/bots",
		"POST /api/projects/{id}/members",
		"POST /api/turns/{id}/abandon",
		"POST /api/turns/{id}/withdraw",
		"POST /hook/{provider}",
		"POST /relay/announce",
		"POST /relay/pane",
		"POST /relay/spawn/abort",
		"POST /relay/spawn/begin",
		"POST /relay/spawn/claim",
		"POST /relay/spawn/finish",
	},
	"lineage": {
		"POST /api/projects/{id}/lineage",
		"POST /api/projects/{id}/lineage/advance",
		"POST /api/projects/{id}/lineage/retire",
		"POST /api/projects/{id}/lineage/claim",
		"PATCH /api/projects/{id}/lineage/claim/{claim_id}",
		"POST /api/projects/{id}/lineage/claim/{claim_id}/abandon",
	},
	"github": {
		"POST /api/projects/{id}/github/refresh",
	},
	"drafts": {
		"PUT /api/drafts/{key}",
	},
	"prefs": {
		"PUT /api/identities/{name}/disabled",
		"PUT /api/identities/{name}/agy-kickstart",
		"PUT /api/kinds/{kind}/disabled",
	},
	"readmarks": {
		"POST /api/bots/{id}/read",
	},
	"ledger": {
		"GET /api/projects/{id}/ledger",
		"POST /api/projects/{id}/ledger",
		"PATCH /api/projects/{id}/ledger/{item_id}",
	},
	"outbox": {
		"GET /api/bots/{id}/outbox",
		"GET /api/bots/{id}/outbox/file",
		"DELETE /api/bots/{id}/outbox/file",
		"GET /api/bots/{id}/local-image",
	},
	"panes": {
		"POST /api/panes/{id}/adopt",
		"POST /api/panes/{id}/close",
		"POST /api/panes/{id}/focus",
		"PUT /api/panes/{id}/alias",
		"POST /api/pane-authorize",
	},
	"projgit": {
		"POST /api/projects/{id}/git/commit",
		"POST /api/projects/{id}/git/push",
		"POST /api/projects/{id}/git/pull",
	},
	"rewind": {
		"POST /api/bots/{id}/rewind",
	},
	"herdr-maintenance": {
		"POST /api/supervisor/herdr-maintenance/open",
		"POST /api/supervisor/herdr-maintenance/end",
		"POST /api/services/herdr-upgrade/notify",
		"POST /api/services/herdr-upgrade/resume/{id}",
	},
	"misc-writes": {
		"POST /api/push/subscriptions",
		"DELETE /api/push/subscriptions",
		"POST /api/push/test",
		"PUT /api/push/settings",
		"POST /api/push/presence",
		"PUT /api/judge/settings",
		"POST /api/judge/collision-check",
		"POST /api/mem/processes/kill",
		"GET /api/mem/processes/pane",
		"GET /api/codex/stop-hook",
		"POST /api/codex/stop-hook/trust",
	},
	"build-remote": {
		"GET /api/build/remote",
		"POST /api/build/remote/test",
		"POST /api/build/remote/install-toolchain",
	},
	"share": {
		"GET /api/bots/{id}/share",
		"POST /api/bots/{id}/share",
		"POST /api/bots/{id}/share/rotate",
	},
	"preview": {
		"POST /api/bots/{id}/preview",
		"DELETE /api/bots/{id}/preview",
		"POST /api/bots/{id}/preview/ticket",
	},
	"release-triage": {
		"POST /api/release-triage/auto",
		"POST /api/release-triage/dispatched",
		"POST /api/release-triage/publish",
		"POST /api/release-triage/verdicts",
	},
	"schedules": {
		"POST /api/projects/{id}/schedules",
		"POST /api/projects/{id}/schedules/rebind",
		"PATCH /api/schedules/{id}",
		"DELETE /api/schedules/{id}",
		"POST /api/schedules/{id}/run",
		"PUT /api/bots/{id}/base-snapshot",
		"DELETE /api/bots/{id}/base-snapshot",
		"POST /api/bots/{id}/base-snapshot/build",
	},
	"build": {
		"POST /build-slots/acquire",
		"POST /build-slots/renew",
		"POST /build-slots/release",
	},
	"cclass": {
		"PUT /api/settings/time-zone",
		"PUT /api/settings/auto-update",
		"PUT /api/settings/external-access",
		"POST /api/bots/{id}/promote",
		"DELETE /api/hosts/{name}/shell-identities/{identity}",
		"POST /api/order",
		"POST /api/hosts/{name}/shells",
		"DELETE /api/hosts/{name}/shells/{pane_id}",
		"POST /api/hosts/{name}/shells/{pane_id}/text",
		"POST /api/hosts/{name}/shells/{pane_id}/login/code",
		"POST /api/hosts/{name}/shells/{pane_id}/keys",
		"POST /api/bots/update-restart",
		"DELETE /api/bots/update-restart",
	},
	"hostcrud": {
		"POST /api/hosts",
		"DELETE /api/hosts/{name}",
		"POST /api/hosts/{name}/reconnect",
		"POST /api/hosts/{name}/tools/refresh",
		"POST /api/hosts/{name}/baseline/apply",
		"POST /api/hosts/{name}/baseline/restore",
	},
	"hostgh": {
		"POST /api/hosts/{name}/gh/login",
		"POST /api/hosts/{name}/gh/cancel",
	},
	"hostlogin": {
		"POST /api/hosts/{name}/identities/{identity}/login",
		"POST /api/hosts/{name}/identities/{identity}/logout",
		"POST /api/hosts/{name}/identities/{identity}/recheck",
		"POST /api/hosts/{name}/agy/logout",
		"POST /api/hosts/{name}/kinds/{kind}/logout",
		"POST /api/hosts/{name}/kinds/{kind}/prelogin-update",
		"POST /api/hosts/{name}/tools/install",
	},
	"hostupdate": {
		"POST /api/hosts/{name}/cli-update",
	},
	"hostherdr": {
		"POST /api/hosts/{name}/herdr-update",
		"POST /api/hosts/{name}/herdr-integration",
	},
	"hostchain": {
		"POST /api/hosts/{name}/agy/install",
		"POST /api/update-chain",
		"POST /api/bots/restart-idle",
		"PATCH /api/bots/restart-idle",
		"DELETE /api/bots/restart-idle",
	},
	"hostidentity": {
		"POST /api/identities",
		"DELETE /api/identities/{name}",
		"POST /api/hosts/{name}/identities/sync",
	},
	"misc": {
		"PUT /api/model-mode",
		"GET /api/fs/dirs",
		"POST /api/fs/dirs",
		"GET /api/attachments/{id}",
	},
	"misc-reads": {
		"GET /api/models",
		"GET /api/mem/processes",
		"GET /api/push/vapid-key",
		"GET /api/push/subscriptions",
		"GET /api/push/settings",
	},
}

const p2Token = "ui-p2-wiring-token"

func p2Setup(t *testing.T) (func(groups, route, token string) (int, []string), []string) {
	t.Helper()
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir, ro := testdb.Fresh(t, strings.ReplaceAll(`
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','PROJECT','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok1','t');
INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES('att1','b1','a.png','image/png',8,'PROJECT/.agents-manager/attachments/a.png','/x','local','ready','t');
`, "PROJECT", project))
	out := filepath.Join(dir, "outbox", "b1")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	attached := filepath.Join(project, ".agents-manager", "attachments")
	if err := os.MkdirAll(attached, 0o755); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	for _, p := range []string{filepath.Join(out, "a.png"), filepath.Join(project, "a.png"), filepath.Join(attached, "a.png")} {
		if err := os.WriteFile(p, png, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vapid := `{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"}`
	if err := os.WriteFile(filepath.Join(dir, "vapid.json"), []byte(vapid), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(p2Token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	handler := routes.Handler(http.NotFoundHandler())
	do := func(groups, route, token string) (int, []string) {
		t.Setenv(deps.P2GroupsEnv, groups)
		seen = nil
		method, path := p2Target(route)
		target := path
		if strings.HasSuffix(path, "/outbox/file") || strings.HasSuffix(path, "/local-image") {
			target += "?path=a.png"
		}
		if path == "/api/models" {
			target += "?kind=claude-api"
		}
		r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
		r.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code, seen
	}
	names := make([]string, 0, len(p2Groups))
	for g := range p2Groups {
		names = append(names, g)
	}
	slices.Sort(names)
	return do, names
}

var p2Fill = strings.NewReplacer("{claim_id}", "c1", "{item_id}", "i1", "{key}", "bot:b1", "{name}", "cc0", "{kind}", "claude", "{pane_id}", "w1-p1", "{identity}", "cc1")

func p2Target(route string) (string, string) {
	method, pattern, _ := strings.Cut(route, " ")
	id := "p1"
	if strings.HasPrefix(pattern, "/api/bots/") {
		id = "b1"
	}
	if strings.HasPrefix(pattern, "/api/attachments/") {
		id = "att1"
	}
	return method, p2Fill.Replace(strings.ReplaceAll(pattern, "{id}", id))
}

func forwardedOnly(route string, code int, seen []string) bool {
	method, path := p2Target(route)
	return code == http.StatusTeapot && len(seen) == 1 && seen[0] == method+" "+path
}

func TestForwardedOnlyNeedsTheExactExpandedPath(t *testing.T) {
	route := "POST /build-slots/acquire"
	for _, seen := range [][]string{{"POST /unrelated"}, {"POST /build-slots/release"}, {"GET /build-slots/acquire"}, {"GET /api/healthz"}, {"POST /build-slots/acquire", "POST /build-slots/acquire"}} {
		if forwardedOnly(route, http.StatusTeapot, seen) {
			t.Errorf("%v accepted as forwarding %s", seen, route)
		}
	}
	if !forwardedOnly(route, http.StatusTeapot, []string{"POST /build-slots/acquire"}) || !forwardedOnly("DELETE /api/bots/{id}/outbox/file", http.StatusTeapot, []string{"DELETE /api/bots/b1/outbox/file"}) {
		t.Fatal("the exact expanded path must pass")
	}
}

func TestEveryRegisteredWriteRouteBelongsToExactlyOneP2Group(t *testing.T) {
	owner := map[string]string{}
	for group, list := range p2Groups {
		for _, route := range list {
			if other, dup := owner[route]; dup {
				t.Errorf("%s is listed under both %s and %s", route, other, group)
			}
			owner[route] = group
		}
	}
	registered := routes.Patterns()
	for route, group := range owner {
		if !slices.Contains(registered, route) {
			t.Errorf("group %s lists %s but nothing registers it", group, route)
		}
	}
	for _, route := range registered {
		if _, ok := owner[route]; !ok && !strings.HasPrefix(route, "GET ") {
			t.Errorf("write route %s is not listed in any P2 group", route)
		}
	}
}

func TestP2RoutesGoToRustUnlessTheirOwnGroupIsEnabled(t *testing.T) {
	do, names := p2Setup(t)
	for _, group := range names {
		others := slices.DeleteFunc(slices.Clone(names), func(g string) bool { return g == group })
		for _, route := range p2Groups[group] {
			for _, env := range []string{"", strings.Join(others, ",")} {
				for _, token := range []string{p2Token, "not-the-ui-token", ""} {
					if code, seen := do(env, route, token); !forwardedOnly(route, code, seen) {
						t.Errorf("%s with %s=%q token=%q must go to Rust untouched, got %d %v", route, deps.P2GroupsEnv, env, token, code, seen)
					}
				}
			}
		}
	}
}

func TestP2GroupNameTakesOverItsRoutes(t *testing.T) {
	do, names := p2Setup(t)
	for _, group := range names {
		for _, route := range p2Groups[group] {
			code, seen := do(group, route, p2Token)
			if strings.HasPrefix(route, "GET ") {
				if code != http.StatusOK || len(seen) != 0 {
					t.Errorf("%s with group %s must be served by Go, got %d %v", route, group, code, seen)
				}
				continue
			}
			if code != http.StatusServiceUnavailable || !slices.Equal(seen, []string{"GET /api/healthz"}) {
				t.Errorf("%s with group %s must reach Go's readiness gate, got %d %v", route, group, code, seen)
			}
		}
	}
}
