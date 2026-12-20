package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"

	_ "modernc.org/sqlite"
)

const httpSurfaceDir = "testdata/http_surface"

func updateHTTPSurface() bool { return os.Getenv("AM_UPDATE_HTTP_SURFACE") == "1" }

func compareHTTPSurfaceGolden(t *testing.T, name string, got []string) {
	t.Helper()
	path := filepath.Join(httpSurfaceDir, name)
	text := strings.Join(got, "\n") + "\n"
	if updateHTTPSurface() {
		if err := os.MkdirAll(httpSurfaceDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (regenerate with AM_UPDATE_HTTP_SURFACE=1)", err)
	}
	if runtime.GOOS == "windows" {
		raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	}
	want := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if runtime.GOOS == "windows" && name == "live.txt" {
		want = windowsLiveSurface(t, want)
	}
	gotSet := map[string]bool{}
	for _, l := range got {
		gotSet[l] = true
	}
	wantSet := map[string]bool{}
	for _, l := range want {
		wantSet[l] = true
	}
	var diff []string
	for _, l := range want {
		if !gotSet[l] {
			diff = append(diff, "- "+l)
		}
	}
	for _, l := range got {
		if !wantSet[l] {
			diff = append(diff, "+ "+l)
		}
	}
	if len(diff) > 0 {
		if len(diff) > 80 {
			diff = append(diff[:80], fmt.Sprintf("… %d more", len(diff)-80))
		}
		t.Errorf("%s drifted from the pinned HTTP surface (regenerate with AM_UPDATE_HTTP_SURFACE=1 only for an intended change):\n%s", path, strings.Join(diff, "\n"))
	}
}

func windowsLiveSurface(t *testing.T, lines []string) []string {
	t.Helper()
	unsupported := map[string]string{
		"DELETE /api/bots/zr-missing-bot/preview":      "preview stop",
		"GET /api/bots/$BOT_B/preview":                 "preview scan",
		"POST /api/bots/zr-missing-bot/preview":        "preview start",
		"POST /api/bots/zr-missing-bot/preview/ticket": "preview stream",
		"POST /api/bots/zr-missing-bot/promote":        "trusted transcript promotion",
		"POST /api/bots/zr-missing-bot/share/rotate":   "private shared folder ACL",
		"GET /api/build/remote":                        "remote Cargo",
		"PUT /api/build/remote":                        "remote Cargo",
		"POST /api/build/remote/install-toolchain":     "remote Cargo",
		"POST /api/build/remote/test":                  "remote Cargo",
		"POST /api/deploy/now":                         "daemon update",
		"POST /api/hosts":                              "SSH remote host",
		"POST /api/hosts/zr-missing-host/reconnect":    "SSH remote host",
		"POST /api/hosts/zr-missing-host/cli-update":   "CLI update",
		"POST /api/hosts/zr-missing-host/herdr-update": "herdr update",
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	bodies := map[string]string{}
	used := map[string]bool{}
	for _, line := range lines {
		if body, ok := strings.CutPrefix(line, "body "); ok {
			id, response, _ := strings.Cut(body, " ")
			bodies[id] = response
			continue
		}
		key, cells, _ := strings.Cut(line, " user=")
		var status int
		var payload string
		if feature, ok := unsupported[key]; ok {
			status = http.StatusUnprocessableEntity
			payload = fmt.Sprintf(`{"error":"unsupported_on_windows","feature":%q,"reason":"unsupported_on_windows"}`, feature)
		} else if key == "GET /api/fs/dirs" {
			status = http.StatusBadRequest
			payload = fmt.Sprintf(`{"error":"bad_request","message":%q}`, home+": directory path is not absolute")
		}
		if status != 0 {
			response := "application/json " + strconv.Quote(payload)
			id := surfaceBodyID(response)
			bodies[id] = response
			user, _, _ := strings.Cut(cells, " ")
			if user == "" || strings.HasPrefix(user, "401:") || strings.HasPrefix(user, "403:") {
				t.Fatalf("unexpected pinned user response for %s: %q", key, user)
			}
			line = strings.ReplaceAll(line, "="+user, fmt.Sprintf("=%d:%s", status, id))
		}
		rows = append(rows, line)
		for _, cell := range strings.Fields(line)[2:] {
			_, value, _ := strings.Cut(cell, "=")
			_, id, _ := strings.Cut(value, ":")
			used[id] = true
		}
	}
	for id := range used {
		rows = append(rows, "body "+id+" "+bodies[id])
	}
	return rows
}

func accessName(a deps.Access) string {
	base := a &^ deps.LiveService
	var name string
	switch base {
	case deps.UserOnly:
		name = "user"
	case deps.UserAndBot:
		name = "user+bot"
	case deps.UserAndProxiedBot:
		name = "user+proxied_bot"
	case deps.SelfAuthenticated:
		name = "self"
	case deps.UserBotAndService:
		name = "user+bot+service"
	case deps.LiveService:
		name = "invalid"
	default:
		name = "access_" + strconv.Itoa(int(base))
	}
	if a&deps.LiveService != 0 {
		name += "+live_service"
	}
	return name
}

func httpSurfaceRouteLines() []string {
	meta := map[string]deps.RouteInfo{}
	for _, r := range deps.RouteTable() {
		meta[r.Method+" "+r.Pattern] = r
	}
	var lines []string
	for _, p := range routes.Patterns() {
		method, pattern, _ := strings.Cut(p, " ")
		r, ok := meta[p]
		if !ok {
			lines = append(lines, fmt.Sprintf("%s %s raw", method, pattern))
			continue
		}
		line := fmt.Sprintf("%s %s access=%s child=%s", method, pattern, accessName(r.Access), r.Child)
		if r.Group != "" {
			line += " group=" + r.Group
		}
		if pol := auth.BotRoutePolicy(method, pattern); pol != "" {
			line += " bot=" + pol
		}
		if auth.IsAgmGatedPattern(pattern) {
			line += " agm_gated"
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return lines
}

func TestHTTPSurfaceRouteTable(t *testing.T) {
	newLiveAuthzFixture(t)
	lines := httpSurfaceRouteLines()
	if len(lines) < 100 {
		t.Fatalf("only %d routes registered", len(lines))
	}
	compareHTTPSurfaceGolden(t, "routes.txt", lines)
}

type httpSurfaceRequest struct {
	contract.RoleRequest
	service string
}

var serviceSurfacePrincipals = []string{"daemon-swap", "herdr-upgrade"}

func httpSurfaceRequests(t *testing.T) []httpSurfaceRequest {
	t.Helper()
	rows, err := contract.LoadRoleRows(filepath.Join("..", "..", "contract", contract.RoleFixture))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	covered := map[string]bool{}
	var base []contract.RoleRequest
	for _, r := range rows {
		covered[r.Method+" "+r.Path] = true
		key := r.Method + " " + r.Target
		if seen[key] {
			continue
		}
		seen[key] = true
		req := r.RoleRequest
		req.Principal = ""
		base = append(base, req)
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, p := range routes.Patterns() {
		method, pattern, _ := strings.Cut(p, " ")
		if covered[p] {
			continue
		}
		covered[p] = true
		req := contract.RoleRequest{Method: method, Path: pattern, Target: param.ReplaceAllString(pattern, "zr-missing")}
		if method != http.MethodGet && method != http.MethodHead {
			req.Body = "{"
		}
		base = append(base, req)
	}
	var out []httpSurfaceRequest
	for _, p := range contract.RolePrincipals {
		for _, r := range base {
			r.Principal = p.Name
			out = append(out, httpSurfaceRequest{RoleRequest: r})
		}
	}
	for _, id := range serviceSurfacePrincipals {
		for _, r := range base {
			r.Principal = "service:" + id
			out = append(out, httpSurfaceRequest{RoleRequest: r, service: id})
		}
	}
	return out
}

func (r httpSurfaceRequest) build(ids contract.RoleIDs) (*http.Request, error) {
	if r.service == "" {
		return ids.Request(r.RoleRequest)
	}
	anon := r.RoleRequest
	anon.Principal = "none"
	req, err := ids.Request(anon)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-AM-Service-Id", r.service)
	req.Header.Set("X-AM-Service-Token", "test-"+r.service)
	return req, nil
}

type writeMark struct{ version, roles int64 }

func installWriteAudit(t *testing.T, conn *sql.DB) func() writeMark {
	t.Helper()
	var seq int
	var name, file string
	if err := conn.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	if file == "" {
		t.Fatal("database has no file to watch")
	}
	watch, err := sql.Open("sqlite", "file:"+file+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	watch.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = watch.Close() })
	return func() writeMark {
		var m writeMark
		if err := watch.QueryRow("PRAGMA data_version").Scan(&m.version); err != nil {
			t.Fatal(err)
		}
		if err := watch.QueryRow("SELECT count(*) FROM supervisor_roles").Scan(&m.roles); err != nil {
			t.Fatal(err)
		}
		return m
	}
}

func surfaceContentType(h http.Header) string {
	ct := h.Get("Content-Type")
	if ct == "" {
		return "-"
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return strconv.Quote(ct)
	}
	if cs := params["charset"]; cs != "" {
		return mt + ";charset=" + strings.ToLower(cs)
	}
	return mt
}

func surfaceShape(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	nl := ""
	if bytes.HasSuffix(body, []byte("\n")) {
		nl = "+nl"
	}
	if len(trimmed) == 0 {
		return "empty"
	}
	var v any
	if json.Unmarshal(trimmed, &v) != nil {
		return "text" + nl
	}
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return "object{" + strings.Join(keys, ",") + "}" + nl
	case []any:
		return "array" + nl
	default:
		return "scalar" + nl
	}
}

var surfaceVolatile = regexp.MustCompile(`"retry_after_secs":\d+`)

func surfaceBody(status int, body []byte) string {
	if status < 300 {
		return surfaceShape(body)
	}
	if bytes.Contains(body, []byte(`"refresh":{`)) {
		head, tail, _ := bytes.Cut(body, []byte(`"refresh":{`))
		tail = surfaceVolatile.ReplaceAll(tail, []byte(`"retry_after_secs":"N"`))
		body = append(append(append([]byte{}, head...), `"refresh":{`...), tail...)
	}
	return strconv.Quote(string(body))
}

var herdrMutations = map[string]bool{
	"pane.send_text": true, "pane.send_keys": true, "pane.close": true, "pane.focus": true, "pane.rename": true,
	"pane.split": true, "pane.move_to_new_tab": true, "agent.start": true, "agent.rename": true, "agent.send_keys": true,
	"workspace.create": true, "workspace.close": true, "tab.create": true, "tab.rename": true, "tab.close": true,
	"probe_session.ensure": true,
}

type surfaceFixture struct {
	handler  http.Handler
	ids      contract.RoleIDs
	conn     *sql.DB
	outbound func() int64
}

func (fx liveAuthzFixture) surface() surfaceFixture {
	return surfaceFixture{handler: fx.handler, ids: fx.ids, conn: fx.conn, outbound: func() int64 {
		n := int64(fx.out.count + len(*fx.calls))
		for _, e := range fx.herdr.Snapshot() {
			if herdrMutations[e.Method] {
				n++
			}
		}
		return n
	}}
}

func newShadowSurfaceFixture(t *testing.T) surfaceFixture {
	t.Helper()
	c, h, ui := shadowAPI(t)
	seedMaintenanceServices(t, c.shadowRoot)
	seed, ids, _ := authzRoleSeed(ui["X-AM-Token"])
	for _, stmt := range seed {
		if _, err := c.conn.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return surfaceFixture{handler: h, ids: ids, conn: c.conn, outbound: c.deny.Calls}
}

func sendSurface(fx surfaceFixture, r httpSurfaceRequest) (int, string, error) {
	req, err := r.build(fx.ids)
	if err != nil {
		return 0, "", err
	}
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	_ = res.Body.Close()
	return res.StatusCode, surfaceContentType(res.Header) + " " + surfaceBody(res.StatusCode, body), nil
}

func surfaceBodyID(response string) string {
	sum := sha256.Sum256([]byte(response))
	return hex.EncodeToString(sum[:4])
}

func probeHTTPSurface(t *testing.T, golden string, newFixture func(*testing.T) surfaceFixture) {
	t.Helper()
	reqs := httpSurfaceRequests(t)
	var rejected []httpSurfaceRequest
	verdict := map[string]string{}
	t.Run("responses", func(t *testing.T) {
		fx := newFixture(t)
		bodies := map[string]string{}
		rows := map[string][]string{}
		for _, r := range reqs {
			status, response, err := sendSurface(fx, r)
			if err != nil {
				t.Fatal(err)
			}
			id := surfaceBodyID(response)
			if prev, ok := bodies[id]; ok && prev != response {
				t.Fatalf("body id %s collides: %s vs %s", id, prev, response)
			}
			bodies[id] = response
			key := r.Method + " " + r.Target
			rows[key] = append(rows[key], fmt.Sprintf("%s=%d:%s", r.Principal, status, id))
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				rejected = append(rejected, r)
				verdict[r.Principal+" "+key] = response
			}
		}
		lines := make([]string, 0, len(bodies)+len(rows))
		for id, response := range bodies {
			lines = append(lines, "body "+id+" "+response)
		}
		for key, cells := range rows {
			lines = append(lines, key+" "+strings.Join(cells, " "))
		}
		sort.Strings(lines)
		compareHTTPSurfaceGolden(t, golden, lines)
	})
	t.Run("rejected_without_side_effects", func(t *testing.T) {
		if len(rejected) == 0 {
			t.Fatal("no rejected request to check")
		}
		fx := newFixture(t)
		writes := installWriteAudit(t, fx.conn)
		var leaks []string
		seededRoles := false
		for _, r := range rejected {
			beforeWrites, beforeOut := writes(), fx.outbound()
			_, response, err := sendSurface(fx, r)
			if err != nil {
				t.Fatal(err)
			}
			key := r.Principal + " " + r.Method + " " + r.Target
			if response != verdict[key] {
				leaks = append(leaks, fmt.Sprintf("%s: answered differently on a fresh daemon: %s", key, response))
			}
			after := writes()
			if after.version != beforeWrites.version {
				if after.version-beforeWrites.version == 1 && beforeWrites.roles == 0 && after.roles == 1 && !seededRoles {
					seededRoles = true
					t.Logf("%s: first AGM role lookup seeded the default supervisor_roles row", key)
				} else {
					leaks = append(leaks, fmt.Sprintf("%s: committed %d db writes", key, after.version-beforeWrites.version))
				}
			}
			if d := fx.outbound() - beforeOut; d != 0 {
				leaks = append(leaks, fmt.Sprintf("%s: made %d outbound calls", key, d))
			}
		}
		before := writes()
		if _, err := fx.conn.Exec("UPDATE projects SET label = label || '.' WHERE id = ?", fx.ids.ProjectB); err != nil {
			t.Fatal(err)
		}
		if writes().version == before.version {
			t.Error("the write audit did not see a committed write")
		}
		if len(leaks) > 0 {
			t.Errorf("%d of %d rejected requests left side effects:\n%s", len(leaks), len(rejected), strings.Join(leaks, "\n"))
		}
		t.Logf("%d rejected requests checked for writes and outbound calls", len(rejected))
	})
}

func TestHTTPSurfaceLiveResponses(t *testing.T) {
	probeHTTPSurface(t, "live.txt", func(t *testing.T) surfaceFixture { return newLiveAuthzFixture(t).surface() })
}

func TestHTTPSurfaceShadowResponses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pinned HTTP surface golden was captured on POSIX (paths in bodies differ on Windows)")
	}
	probeHTTPSurface(t, "shadow.txt", newShadowSurfaceFixture)
}
