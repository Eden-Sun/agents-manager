package contract

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var p3Groups = deps.RegisteredGroups()

func p3Requests(t *testing.T, owned, rust map[string]bool) []Case {
	t.Helper()
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var out []Case
	for _, c := range cases {
		out = append(out, c)
		if c.Principal != "bot" {
			continue
		}
		for _, principal := range []string{"child", "none"} {
			other := c
			other.Principal, other.Expect = principal, ""
			out = append(out, other)
		}
		if owned[routeKey(c.Method, c.Path)] || c.Method != http.MethodGet && answers405(owned, rust, c) {
			user := c
			user.Principal, user.Expect = "user", ""
			out = append(out, user)
		}
	}
	return out
}

func TestP3GroupsLetGoKeepEveryRouteItServes(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, strings.Join(p3Groups, ","))
	owned := goOwnedRoutes()
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, c := range cases {
		if c.Principal != "bot" || !owned[routeKey(c.Method, c.Path)] {
			continue
		}
		req, err := http.NewRequest(c.Method, "http://go"+c.Target, nil)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		if mine, group, pattern := deps.IsGoOwnedRoute(req); !mine {
			t.Errorf("%s %s (%s): group %q is not enabled by the P3 matrix, so every request would be forwarded to Rust", c.Method, c.Path, pattern, group)
		}
	}
	if checked == 0 {
		t.Fatal("no Go-owned route in the scope matrix")
	}
	t.Logf("%d Go-owned routes stay in Go with groups %v", checked, p3Groups)
}

func scrub(target Target, body []byte) string {
	var pairs []string
	for _, kv := range [][2]string{
		{target.ChildToken, "$CHILD_TOKEN"}, {target.ChildSpawn, "$CHILD_SPAWN"}, {target.ChildID, "$CHILD"},
		{target.BotAToken, "$BOT_A_TOKEN"}, {target.BotA, "$BOT_A"}, {target.BotB, "$BOT_B"},
		{target.UIToken, "$UI_TOKEN"}, {target.DataDir, "$DATA_DIR"}, {target.Home, "$HOME"},
	} {
		if kv[0] != "" && kv[0] != kv[1] {
			pairs = append(pairs, kv[0], kv[1])
		}
	}
	return strings.NewReplacer(pairs...).Replace(string(body))
}

func errorBody(target Target, r reply) string {
	if r.status < 400 {
		return fmt.Sprint(r.status)
	}
	return fmt.Sprintf("%d %s", r.status, scrub(target, r.body))
}

func TestP3ScopeMatrixAgreesWithRust(t *testing.T) {
	b := p2Bins(t)
	pending := loadPending(t)
	owned := goOwnedRoutes()
	rust := rustMethods(t)
	direct := startRust(t, b)
	behind := startRust(t, b)
	front, rec := startGo(t, b, behind, p3Groups)
	for principal, status := range map[string]int{"child": http.StatusOK, "bot": http.StatusOK, "user": http.StatusOK, "none": http.StatusUnauthorized} {
		probe := Case{Method: http.MethodGet, Principal: principal, Target: "/api/state"}
		if want, got := send(t, direct, probe), send(t, front, probe); want.status != status && principal != "bot" || got.status != want.status {
			t.Fatalf("%s credentials are not wired: Rust %s, Go %s", principal, denial(want), denial(got))
		}
	}
	diffs := map[string][]string{}
	var answered, forwarded int
	requests := p3Requests(t, owned, rust)
	for _, c := range requests {
		want := send(t, direct, c)
		rec.take()
		got := send(t, front, c)
		seen := rec.take()
		key := c.Method + " " + c.Path
		name := c.Principal + " " + key
		sent := slices.ContainsFunc(seen, func(s string) bool {
			return strings.HasPrefix(s, c.Method+" ") && s != "GET /api/healthz" || c.Path == "/api/healthz" && s == "GET /api/healthz"
		})
		p, isPending := pending[key]
		if strings.HasPrefix(c.Path, "/internal/") {
			if got.status != http.StatusNotFound || len(seen) != 0 || want.status != http.StatusForbidden {
				t.Errorf("%s: the Go entry must answer 404 without forwarding (Rust %s, Go %s, upstream %v)", name, denial(want), denial(got), seen)
			}
			continue
		}
		if sent {
			forwarded++
		} else {
			answered++
		}
		if isPending && p.ticket == "go-webui" {
			if sent {
				t.Errorf("%s: Go must serve the embedded UI itself, but forwarded it", name)
			}
			continue
		}
		if isPending && !sent {
			t.Errorf("%s: listed as pending (%s) but Go answered it itself with %s", name, p.ticket, denial(got))
		}
		if answers405(owned, rust, c) && c.Principal == "user" && want.status != http.StatusMethodNotAllowed {
			t.Errorf("%s: Go answers 405 for this method, but Rust answered the user with %s", name, denial(want))
		}
		if answers405(owned, rust, c) && c.Principal == "user" && sent {
			t.Errorf("%s: Go answers 405 for this user request, but forwarded it to Rust", name)
		}
		if errorBody(direct, want) != errorBody(behind, got) {
			owner := "Go"
			if isPending {
				owner = "proxy, " + p.ticket
			}
			diffs[owner] = append(diffs[owner], fmt.Sprintf("%s: Rust %s, Go %s", name, errorBody(direct, want), errorBody(behind, got)))
		}
		if c.Expect != "" {
			for side, r := range map[string]reply{"Rust": want, "Go": got} {
				if ok, err := Matches(c.Expect, r.status, string(r.body)); err != nil || !ok {
					t.Errorf("%s: %s breaks the %s rule with %s %v", name, side, c.Expect, denial(r), err)
				}
			}
		}
	}
	owners := make([]string, 0, len(diffs))
	for owner := range diffs {
		owners = append(owners, owner)
	}
	sort.Strings(owners)
	for _, owner := range owners {
		t.Errorf("%d diffs (%s):\n%s", len(diffs[owner]), owner, strings.Join(diffs[owner], "\n"))
	}
	t.Logf("%d requests; Go answered %d, forwarded %d", len(requests), answered, forwarded)
}

type wsCredential struct {
	name    string
	token   func(Target) string
	headers func(Target) string
}

var wsCredentials = []wsCredential{
	{"user", func(t Target) string { return t.UIToken }, func(Target) string { return "" }},
	{"none", func(Target) string { return "" }, func(Target) string { return "" }},
	{"bot token alone", func(t Target) string { return t.BotAToken }, func(Target) string { return "" }},
	{"user+bot", func(t Target) string { return t.UIToken }, func(t Target) string {
		return "X-AM-Bot-Id: " + t.BotA + "\r\nX-AM-Bot-Token: " + t.BotAToken + "\r\n"
	}},
	{"user+partial bot", func(t Target) string { return t.UIToken }, func(Target) string { return "X-AM-Bot-Token: ignored\r\n" }},
	{"user+child id", func(t Target) string { return t.UIToken }, func(Target) string { return "X-AM-Child-Spawn-Id: ignored\r\n" }},
	{"user+child token", func(t Target) string { return t.UIToken }, func(Target) string { return "X-AM-Child-Token: ignored\r\n" }},
	{"user+child", func(t Target) string { return t.UIToken }, func(t Target) string {
		return "X-AM-Child-Spawn-Id: " + t.ChildSpawn + "\r\nX-AM-Child-Token: " + t.ChildToken + "\r\n"
	}},
	{"user+service", func(t Target) string { return t.UIToken }, func(Target) string {
		return "X-AM-Service-Id: unknown\r\nX-AM-Service-Token: ignored\r\n"
	}},
	{"user header", func(Target) string { return "" }, func(t Target) string { return "X-AM-Token: " + t.UIToken + "\r\n" }},
	{"user+foreign origin", func(t Target) string { return t.UIToken }, func(Target) string { return "Origin: http://evil.example\r\n" }},
	{"user+loopback origin", func(t Target) string { return t.UIToken }, func(Target) string { return "Origin: http://127.0.0.1\r\n" }},
	{"wrong token", func(Target) string { return "not-the-token" }, func(Target) string { return "" }},
}

var wsPaths = []string{
	"/ws", "/ws/", "//ws", "/w%73", "/ws%2f", "/ws%252f", "/WS", "/ws/../ws", "/ws/%2e%2e/ws", "/foo/../ws", "/api/ws",
	"/api/hosts/local/shells/w1:p1/stream", "/api/hosts/local/shells/w1%3Ap1/stream", "/api/hosts/local/shells/w1:p1/stream/",
}

var upgradable = map[string]bool{"/ws": true, "/api/hosts/local/shells/w1:p1/stream": true, "/api/hosts/local/shells/w1%3Ap1/stream": true}

func upgradeStatus(t *testing.T, target Target, path string, cred wsCredential) int {
	t.Helper()
	u, err := url.Parse(target.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	query := ""
	if tok := cred.token(target); tok != "" {
		query = "?token=" + url.QueryEscape(tok)
	}
	fmt.Fprintf(conn, "GET %s%s HTTP/1.1\r\nHost: %s\r\n%sUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", path, query, u.Host, cred.headers(target))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("%s %s on %s: %v", cred.name, path, u.Host, err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestP3WebSocketMatrixAgreesWithRust(t *testing.T) {
	b := p2Bins(t)
	direct := startRust(t, b)
	behind := startRust(t, b)
	front, _ := startGo(t, b, behind, p3Groups)
	upgraded := 0
	for _, path := range wsPaths {
		for _, cred := range wsCredentials {
			want, got := upgradeStatus(t, direct, path, cred), upgradeStatus(t, front, path, cred)
			if want != got {
				t.Errorf("%s %s: Rust %d, Go %d", cred.name, path, want, got)
			}
			if want == http.StatusSwitchingProtocols {
				upgraded++
				if !upgradable[path] || cred.name != "user" && cred.name != "user+loopback origin" {
					t.Errorf("%s %s: Rust upgraded a request the WS guard must refuse", cred.name, path)
				}
			}
		}
	}
	if upgraded == 0 {
		t.Fatal("no request upgraded: the user path is not wired, so every denial above proves nothing")
	}
}
