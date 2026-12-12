package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c1"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c2"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c4"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c6"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestPlanIsThe25UngroupedReadRoutesGoServes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "get_routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var known []struct {
		Path   string `json:"path"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(raw, &known); err != nil {
		t.Fatal(err)
	}
	batches := map[string]int{}
	for _, r := range plan {
		batches[r.batch]++
		if !slices.ContainsFunc(known, func(k struct {
			Path   string `json:"path"`
			Source string `json:"source"`
		}) bool {
			return k.Path == r.pattern && k.Source == "db"
		}) {
			t.Errorf("%s is not a db-backed GET in get_routes.json", r.pattern)
		}
		access, ok := deps.AccessOf(http.MethodGet, r.pattern)
		if !ok {
			t.Errorf("%s has no Go handler", r.pattern)
			continue
		}
		if got := access == deps.UserAndProxiedBot; got != r.forwardsStranger {
			t.Errorf("%s: Go forwards strangers = %v, plan says %v", r.pattern, got, r.forwardsStranger)
		}
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1"+strings.Replace(r.pattern, "{id}", "x", 1), nil)
		if err != nil {
			t.Fatal(err)
		}
		if owned, group, pattern := deps.IsGoOwnedRoute(req); !owned || group != "" || pattern != "GET "+r.pattern {
			t.Errorf("%s: owned=%v group=%q pattern=%q", r.pattern, owned, group, pattern)
		}
	}
	if batches["1A"] != 18 || batches["1B"] != 6 || batches["1C"] != 1 {
		t.Fatalf("batches = %v", batches)
	}
}

func TestTwoAgreeingSidesPassOnEveryRoute(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	o := runTool(t, rust, goSide)
	if o.code != exitPass || !o.rep.Passed || !o.rep.ServedByChecked {
		t.Fatalf("exit %d\n%s%s", o.code, o.stdout, o.stderr)
	}
	if len(o.rep.Routes) != 25 {
		t.Fatalf("%d routes", len(o.rep.Routes))
	}
	for _, r := range o.rep.Routes {
		if r.Samples == 0 || r.NoSample || r.Same+r.Forwarded != r.Cases || r.Requests < 3*r.Cases {
			t.Errorf("%s: %+v", r.Route, r.counts)
		}
		if wantEmpty := r.Route == "/api/intents"; r.EmptyData != wantEmpty {
			t.Errorf("%s: empty_data = %v", r.Route, r.EmptyData)
		}
	}
	for _, s := range []*fakeSide{rust, goSide} {
		if len(s.methods) != 1 || !s.methods[http.MethodGet] {
			t.Errorf("methods used: %v", s.methods)
		}
	}
	if goSide.seen["/api/state"] != 0 {
		t.Error("sampling must read Rust only")
	}
	assertNothingSensitive(t, o)
}

func TestReportFileIsPrivateEvenOverAnOlderFile(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	path := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--rust", rust.server.URL, "--go", goSide.server.URL, "--data-dir", tokenDir(t, fakeToken),
		"--routes", "/api/model-mode", "--json-out", path}, &stdout, &stderr)
	if code != exitPass {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	left, _ := os.ReadDir(filepath.Dir(path))
	if len(left) != 1 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestRouteSubsetAndBatches(t *testing.T) {
	for list, want := range map[string]int{"": 25, "1A": 18, "1B,1C": 7, "/api/drafts": 1, "/api/drafts, 1C": 2, "1A,/api/drafts": 18} {
		got, err := selectRoutes(list)
		if err != nil || len(got) != want {
			t.Errorf("%q: %d routes, %v", list, len(got), err)
		}
	}
	for _, list := range []string{"/api/spawn-authority", "/api/state", "1A,", "nope"} {
		if _, err := selectRoutes(list); err == nil {
			t.Errorf("%q was accepted", list)
		}
	}
}

func TestBadArgumentsAreRefusedWithoutEchoingThem(t *testing.T) {
	good := []string{"--rust", "http://127.0.0.1:1", "--go", "http://127.0.0.1:2", "--data-dir", tokenDir(t, fakeToken)}
	with := func(pairs ...string) []string { return append(slices.Clone(good), pairs...) }
	cases := map[string][]string{
		"remote host":         with("--rust", "http://192.0.2.7:7788"),
		"host name":           with("--go", "http://hush-hush.example:7788"),
		"loopback look-alike": with("--go", "http://127.0.0.1.hush-hush.example:7788"),
		"password":            with("--rust", "http://u:hush-hush@127.0.0.1:3"),
		"unparsable":          with("--rust", "http://u:hush-hush@127.0.0.1:%zz"),
		"query":               with("--rust", "http://127.0.0.1:3/?token=hush-hush"),
		"path":                with("--rust", "http://127.0.0.1:3/hush-hush"),
		"https":               with("--rust", "https://127.0.0.1:3"),
		"no port":             with("--rust", "http://127.0.0.1"),
		"missing":             good[2:],
		"same port":           with("--go", "http://localhost:1"),
		"positional":          with("hush-hush"),
		"route":               with("--routes", "/api/bots/hush-hush/messages"),
		"samples":             with("--samples", "0"),
		"timeout":             with("--timeout", "0s"),
		"no data dir":         with("--data-dir", ""),
		"no token":            with("--data-dir", filepath.Join(t.TempDir(), "hush-hush")),
		"empty token":         with("--data-dir", tokenDir(t, "")),
		"broken token":        with("--data-dir", tokenDir(t, "hush-hush\nhush-hush")),
		"skip on production":  with("--rust", "http://127.0.0.1:7788", "--test-skip-served-by"),
		"json-out directory":  with("--json-out", t.TempDir()),
	}
	for name, args := range cases {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != exitUsage {
			t.Errorf("%s: exit %d", name, code)
		}
		if stderr.Len() == 0 || strings.Contains(stderr.String()+stdout.String(), "hush") {
			t.Errorf("%s: stderr %q", name, stderr.String())
		}
	}
}

func TestDialerRefusesAnythingButLoopback(t *testing.T) {
	for address, ok := range map[string]bool{"127.0.0.1:80": true, "127.9.9.9:80": true, "[::1]:80": true, "192.0.2.7:80": false, "0.0.0.0:80": false, "[2001:db8::1]:80": false, "x": false} {
		if err := dialLoopbackOnly("tcp", address, nil); (err == nil) != ok {
			t.Errorf("%s: %v", address, err)
		}
	}
	transport, ok := newClient(base{}, "", time.Second).http.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatal("the client must never use a proxy")
	}
}

func TestNoValueIDOrCredentialEscapesWhenEverythingDiffers(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	for path, body := range goSide.bodies {
		body = strings.ReplaceAll(body, "機密對話", "機密對話！")
		body = strings.ReplaceAll(body, `"`+lineName+`":1`, `"`+lineName+`":"`+fakeToken+`"`)
		body = strings.ReplaceAll(body, `":1}`, `":2}`)
		goSide.bodies[path] = strings.Replace(body, "{", `{"`+liveBot+`":"`+fakeToken+`","`+strings.ToLower(lineName)+`":1,`, 1)
	}
	goSide.override = func(w http.ResponseWriter, r *http.Request, _ int) bool {
		if r.URL.RawQuery == "cutover_diff_unknown=1" {
			w.Header().Set("Content-Type", "text/"+secretContent)
			_, _ = w.Write([]byte(fakeToken + messageOne))
			return true
		}
		return false
	}
	o := runTool(t, rust, goSide)
	if o.code != exitFail || o.rep.Passed {
		t.Fatalf("exit %d", o.code)
	}
	for _, r := range o.rep.Routes {
		if r.Diff == 0 || r.Passed || len(r.Findings) == 0 {
			t.Errorf("%s reported no difference", r.Route)
		}
	}
	assertNothingSensitive(t, o)
	if !strings.Contains(o.raw, "<key#") || !strings.Contains(o.raw, "$.messages[].content") {
		t.Errorf("paths are missing from the report:\n%s", o.stdout)
	}
}

func TestErrorsNeverQuoteTheRequest(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	goSide.server.Close()
	d := testDiffer(t, rust, goSide)
	rep := d.run(context.Background(), mustSelect(t, "/api/schedules/{id}"))
	var stdout bytes.Buffer
	rep.writeText(&stdout)
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || rep.Total.Errors == 0 || !strings.Contains(stdout.String(), "go_connection_refused") {
		t.Fatalf("%s", stdout.String())
	}
	assertNothingSensitive(t, outcome{stdout: stdout.String(), raw: string(raw)})
}

func mustSelect(t *testing.T, list string) []route {
	t.Helper()
	routes, err := selectRoutes(list)
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

func TestTranslateLimitCasesFailWhenForwardedToRust(t *testing.T) {
	rust, goSide := newSide(t, false), newSide(t, true)
	expected := map[string]bool{"limit=-1": false, "limit=99999999999999999999": false, "limit=abc": false, "limit=": false, "limit=1.5": false, "limit=%2B1": false}
	goSide.override = func(w http.ResponseWriter, r *http.Request, _ int) bool {
		if r.URL.Path == "/api/translate-records" {
			if _, ok := expected[r.URL.RawQuery]; ok {
				w.Header().Del(servedByHeader)
			}
		}
		return false
	}
	out := runTool(t, rust, goSide, "--routes", "/api/translate-records")
	report := out.route(t, "/api/translate-records")
	if out.code != exitFail || out.rep.Passed || report.Passed || report.NotServedByGo != len(expected) || report.Forwarded != 0 {
		t.Fatalf("exit=%d report=%+v", out.code, report.counts)
	}
	for _, finding := range report.Findings {
		if _, ok := expected[finding.Request]; !ok || finding.Outcome != outcomeNotServed {
			t.Fatalf("unexpected finding: %+v", finding)
		}
		expected[finding.Request] = true
	}
	for query, seen := range expected {
		if !seen {
			t.Errorf("missing not-served finding for %s", query)
		}
	}
}
