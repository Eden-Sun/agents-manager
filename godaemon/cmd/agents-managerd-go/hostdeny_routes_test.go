package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	hostDenyUIToken    = "ui-hostdeny-token"
	hostDenySvcID      = "daemon-swap"
	hostDenySvcTok     = "svc-hostdeny-token"
	hostDenyBody       = `{"name":"box1","ssh":"me@box1","kind":"claude","via_bot_id":"b1","confirm":true}`
	hostDenyChildSpawn = "spawn-1"
	hostDenyChildTok   = "child-token-1"
)

type hostDenyChildAuth struct{}

func (hostDenyChildAuth) ChildAuthWired() bool { return true }

func (hostDenyChildAuth) AuthenticateChild(_ context.Context, spawnID, token string) (string, string, int) {
	if spawnID == hostDenyChildSpawn && token == hostDenyChildTok {
		return "child-1", "b1", 0
	}
	return "", "", http.StatusUnauthorized
}

var hostDenyRoutesElsewhere = map[string]string{
	"GET /api/integration-updates": "bot 可讀，不在主機管理拒絕表裡",
}

var hostDenyGroups = []string{"hostcrud", "hostgh", "hostlogin", "hostupdate", "hostherdr", "hostchain", "hostidentity"}

var hostDenyRoutes = []string{
	"POST /api/hosts",
	"DELETE /api/hosts/{name}",
	"POST /api/hosts/{name}/reconnect",
	"POST /api/hosts/{name}/tools/refresh",
	"POST /api/hosts/{name}/tools/install",
	"POST /api/hosts/{name}/baseline/apply",
	"POST /api/hosts/{name}/baseline/restore",
	"GET /api/hosts/{name}/baseline/plan",
	"GET /api/hosts/{name}/baseline/backups",
	"GET /api/hosts/{name}/gh",
	"POST /api/hosts/{name}/gh/login",
	"POST /api/hosts/{name}/gh/cancel",
	"POST /api/hosts/{name}/identities/{identity}/login",
	"POST /api/hosts/{name}/identities/{identity}/recheck",
	"POST /api/hosts/{name}/identities/{identity}/logout",
	"POST /api/hosts/{name}/agy/logout",
	"POST /api/hosts/{name}/kinds/{kind}/logout",
	"POST /api/hosts/{name}/kinds/{kind}/prelogin-update",
	"POST /api/hosts/{name}/agy/install",
	"POST /api/bots/restart-idle",
	"POST /api/identities",
	"DELETE /api/identities/{name}",
	"GET /api/hosts/{name}/identities/sync-plan",
	"POST /api/hosts/{name}/identities/sync",
}

var hostDenyFill = strings.NewReplacer("{name}", "box1", "{identity}", "cc1", "{kind}", "claude")

func hostDenyTarget(route string) (string, string) {
	method, pattern, _ := strings.Cut(route, " ")
	return method, hostDenyFill.Replace(pattern)
}

func hostDenyState(t *testing.T, conn *sql.DB, roots ...string) string {
	t.Helper()
	var b strings.Builder
	tables, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := tables.Close(); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		rows, err := conn.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s|%v\n", n, vals)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if strings.Contains(d.Name(), ".db") || strings.Contains(d.Name(), ".sqlite") || strings.HasSuffix(d.Name(), "-wal") || strings.HasSuffix(d.Name(), "-shm") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			fmt.Fprintf(&b, "file|%s|%d|%s|%s\n", p, info.Size(), info.ModTime().UTC().Format("2006-01-02T15:04:05.999999999Z"), hex.EncodeToString(sum[:]))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func TestHostManagementRoutesRefuseBotChildAndServiceWithoutSideEffects(t *testing.T) {
	runHostDeny(t, hostDenyRoutes)
}

func runHostDeny(t *testing.T, table []string) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, ro := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/tmp/p1','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok1','t');
`)
	var upstream []string
	deps.Configure(deps.Deps{
		DB:            ro,
		DataDir:       dir,
		UIToken:       auth.Fixed(hostDenyUIToken),
		ServiceTokens: map[string]auth.Token{hostDenySvcID: auth.Fixed(hostDenySvcTok)},
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/healthz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			upstream = append(upstream, r.Method+" "+r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("X-AM-Token") != "" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden","reason":"user_only"}`))
		}),
	})
	deps.SetChildAuthenticator(hostDenyChildAuth{})
	t.Cleanup(func() { deps.SetChildAuthenticator(nil) })
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, strings.Join(hostDenyGroups, ","))
	handler := routes.Handler(http.NotFoundHandler())

	registered := routes.Patterns()
	for _, route := range table {
		if !slices.Contains(registered, route) {
			t.Fatalf("%s is in the host-management table but nothing registers it", route)
		}
	}

	principals := []struct {
		name    string
		headers map[string]string
	}{
		{"bot", map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok1"}},
		{"child", map[string]string{"X-AM-Child-Spawn-Id": hostDenyChildSpawn, "X-AM-Child-Token": hostDenyChildTok}},
		{"service", map[string]string{"X-AM-Service-Id": hostDenySvcID, "X-AM-Service-Token": hostDenySvcTok}},
	}

	send := func(route string, headers map[string]string) (int, string, []string) {
		method, path := hostDenyTarget(route)
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(hostDenyBody))
		r.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		upstream = nil
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code, w.Body.String(), upstream
	}

	for _, route := range table {
		for _, p := range principals {
			before := hostDenyState(t, ro, home, dir)
			code, body, seen := send(route, p.headers)
			after := hostDenyState(t, ro, home, dir)
			if code != http.StatusForbidden {
				t.Errorf("%s as %s: want 403, got %d %s", route, p.name, code, body)
			}
			if p.name == "child" {
				want := hostDenyChildBody(route)
				if body != want {
					t.Errorf("%s as child: want %s, got %s", route, want, body)
				}
			}
			if before != after {
				t.Errorf("%s as %s changed state (DB or files) before the 403", route, p.name)
			}
			if len(seen) != 0 {
				t.Errorf("%s as %s: Go must refuse without forwarding, but Rust was called: %v", route, p.name, seen)
			}
		}
		code, body, _ := send(route, map[string]string{"X-AM-Token": hostDenyUIToken})
		if code == http.StatusForbidden && strings.Contains(body, "user_only") {
			t.Errorf("%s as the user is refused as user_only: the table no longer reaches the handler", route)
		}
	}
}

func hostDenyChildBody(route string) string {
	if method, _, _ := strings.Cut(route, " "); method == http.MethodGet {
		return `{"error":"forbidden","reason":"user_only"}`
	}
	return `{"error":"child_scope_denied"}`
}

func TestEveryRouteInTheHostManagementGroupsIsInTheDenyTable(t *testing.T) {
	covered := map[string]bool{}
	for _, route := range hostDenyRoutes {
		covered[route] = true
	}
	for _, c := range hdWiredRoutes {
		covered[c.route] = true
	}
	for _, group := range hostDenyGroups {
		for _, route := range hostP2Routes[group] {
			if _, ok := hostDenyRoutesElsewhere[route]; ok || covered[route] {
				continue
			}
			t.Errorf("%s is registered in group %s but is not in the host-management deny table", route, group)
		}
	}
}
