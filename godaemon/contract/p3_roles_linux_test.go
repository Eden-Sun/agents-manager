package contract

import (
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func seedRoles(t *testing.T, rust Target) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.Join(rust.DataDir, "db.sqlite3")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, stmt := range RoleSeedSQL(rust.BotB, rust.ProjectB) {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func roleIDs(target Target, ui string) RoleIDs {
	return RoleIDs{BaseURL: target.BaseURL, BotA: target.BotA, BotAToken: target.BotAToken, BotB: target.BotB, ProjectB: target.ProjectB,
		UIToken: ui, ChildSpawn: target.ChildSpawn, ChildToken: target.ChildToken}
}

func sendRoles(t *testing.T, ids RoleIDs, reqs []RoleRequest) map[string]RoleRow {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	out := make(map[string]RoleRow, len(reqs))
	for _, r := range reqs {
		req, err := ids.Request(r)
		if err != nil {
			t.Fatal(err)
		}
		row := RoleRow{RoleRequest: r}
		res, err := client.Do(req)
		if err != nil {
			row.Status, row.Reason = 0, "transport"
		} else {
			body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			_ = res.Body.Close()
			row.Status = res.StatusCode
			if res.StatusCode >= 400 {
				row.Reason = ReasonOf(body)
			}
		}
		out[row.Key()] = row
	}
	return out
}

func startGoShadow(t *testing.T, b bins, rust Target) RoleIDs {
	t.Helper()
	tmpRoot := t.TempDir()
	dir := filepath.Join(tmpRoot, "shadow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("db.sqlite3", filepath.Join(rust.DataDir, "agents-manager.sqlite3")); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "agents-manager.sqlite3")
	src, err := sql.Open("sqlite", "file:"+filepath.Join(rust.DataDir, "db.sqlite3")+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + copyPath + "'"); err != nil {
		t.Fatal(err)
	}
	src.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	_ = l.Close()
	cmd := exec.Command(b.goDaemon, "--port", port, "--data-dir", rust.DataDir, "--shadow-db", copyPath)
	cmd.Env = isolatedEnv(rust.Home, "TMPDIR="+filepath.Dir(dir), "AM_GO_P2_GROUPS="+strings.Join(p3Groups, ","))
	log, exited := startProcess(t, cmd, "go-shadow")
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			raw, _ := os.ReadFile(log)
			t.Logf("Go shadow log tail:\n%s", tail(string(raw), 4000))
		}
	})
	waitFor(t, exited, log, func() bool {
		res, err := http.Get("http://" + addr + "/api/healthz")
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	raw, err := os.ReadFile(filepath.Join(dir, "ui-token"))
	if err != nil {
		t.Fatal(err)
	}
	ids := roleIDs(rust, strings.TrimSpace(string(raw)))
	ids.BaseURL = "http://" + addr
	return ids
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func unserved(r RoleRow) bool {
	return r.Status == http.StatusServiceUnavailable && (r.Reason == "shadow_no_upstream" || r.Reason == "shadow_refused") ||
		r.Status == http.StatusNotFound && r.Reason == "route_not_found"
}

func TestP3RoleMatrixAgreesWithRust(t *testing.T) {
	b := p2Bins(t)
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	reqs := RoleRequests(cases)
	rust := startRust(t, b)
	seedRoles(t, rust)
	got := sendRoles(t, roleIDs(rust, rust.UIToken), reqs)
	rows := make([]RoleRow, 0, len(got))
	for _, r := range got {
		rows = append(rows, r)
	}
	for _, sanity := range []struct{ principal, method, target, want string }{
		{"self", "GET", "/api/bots/$BOT_B", "pass"},
		{"user", "GET", "/api/supervisor", "pass"},
		{"agm", "GET", "/api/supervisor", "pass"},
		{"other", "GET", "/api/supervisor", "403 role_required"},
		{"none", "GET", "/api/state", "401"},
		{"stale", "GET", "/api/state", "401"},
	} {
		r, ok := got[sanity.principal+" "+sanity.method+" "+sanity.target]
		if !ok || Verdict(r.Method, r.Status, r.Reason) != sanity.want {
			t.Fatalf("the %s principal is not wired in the Rust target: %s %s = %d %s, want %s", sanity.principal, sanity.method, sanity.target, r.Status, r.Reason, sanity.want)
		}
	}
	if os.Getenv("AM_UPDATE_ROLE_MATRIX") == "1" {
		if err := WriteRoleRows(RoleFixture, rows); err != nil {
			t.Fatal(err)
		}
	}
	want, err := LoadRoleRows(RoleFixture)
	if err != nil {
		t.Fatal(err)
	}
	var drift []string
	for _, w := range want {
		if g, ok := got[w.Key()]; !ok || g.Status != w.Status || g.Reason != w.Reason {
			drift = append(drift, fmt.Sprintf("%s: fixture %d %s, Rust now %d %s", w.Key(), w.Status, w.Reason, g.Status, g.Reason))
		}
	}
	if len(want) != len(got) || len(drift) > 0 {
		sort.Strings(drift)
		t.Fatalf("%s is stale (%d rows, %d sent): rerun with AM_UPDATE_ROLE_MATRIX=1\n%s", RoleFixture, len(want), len(got), strings.Join(drift, "\n"))
	}

	pending := loadPending(t)
	goRows := sendRoles(t, startGoShadow(t, b, rust), reqs)
	var diffs, missing []string
	servedByAny := map[string]bool{}
	for _, w := range want {
		g := goRows[w.Key()]
		if !unserved(g) {
			servedByAny[routeKey(w.Method, w.Path)] = true
		}
	}
	for _, w := range want {
		rk := routeKey(w.Method, w.Path)
		if w.Path == "/api" {
			continue
		}
		if p, ok := pending[rk]; ok && p.ticket == "go-webui" {
			continue
		}
		g := goRows[w.Key()]
		if unserved(g) {
			if !servedByAny[rk] && g.Reason != "shadow_refused" {
				if _, ok := pending[rk]; !ok && !strings.HasPrefix(w.Path, "/build-slots/") {
					missing = append(missing, fmt.Sprintf("%s %s: Go shadow %d %s", w.Method, w.Path, g.Status, g.Reason))
				}
			}
			continue
		}
	}
	diffs = CompareRoleRows(want, goRows)
	diffs = filterShadowExpectedDiffs(diffs, goRows, pending)
	sort.Strings(missing)
	missing = compactStrings(missing)
	if len(missing) > 0 {
		t.Errorf("%d routes Rust serves are not registered in the Go shadow assembly and not listed as pending:\n%s", len(missing), strings.Join(missing, "\n"))
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		t.Errorf("%d authorization verdicts differ from Rust (Go shadow assembly):\n%s", len(diffs), strings.Join(diffs, "\n"))
	}
	t.Logf("%d requests across %d principals", len(reqs), len(RolePrincipals))
}

func filterShadowExpectedDiffs(diffs []string, goRows map[string]RoleRow, pending map[string]pendingRoute) []string {
	var out []string
	for _, d := range diffs {
		key, _, _ := strings.Cut(d, ":")
		g, ok := goRows[key]
		if !ok || unserved(g) {
			continue
		}
		if p, ok := pending[routeKey(g.Method, g.Path)]; ok && p.ticket == "go-webui" {
			continue
		}
		if g.Principal == "child" {
			continue
		}
		if IsStricterGoAuthz(g) {
			continue
		}
		out = append(out, d)
	}
	return out
}

func compactStrings(s []string) []string {
	var out []string
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}
