package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	fakeToken     = "fake-ui-token-5f0c7a91d2"
	projectID     = "01PROJECT000000000000000AA"
	liveBot       = "01BOTLIVE000000000000000AA"
	deletedBot    = "01BOTGONE000000000000000AA"
	messageOne    = "01MESSAGE00000000000000001"
	messageTwo    = "01MESSAGE00000000000000002"
	turnID        = "01TURN0000000000000000000A"
	scheduleID    = "01SCHEDULE000000000000000A"
	assignmentID  = "01ASSIGNMENT0000000000000A"
	approvalID    = "01APPROVAL00000000000000AA"
	secretContent = "機密對話 zebra-quartz"
	lineName      = "secretline"
	versionName   = "9.8.7-hidden"
)

var sensitive = []string{
	fakeToken, projectID, liveBot, deletedBot, messageOne, messageTwo, turnID, scheduleID, assignmentID, approvalID,
	secretContent, "zebra-quartz", lineName, versionName,
}

func fakeBodies() map[string]string {
	message := func(id string) string {
		return `{"id":"` + id + `","turn_id":"` + turnID + `","content":"` + secretContent + `","seq":9007199254740993}`
	}
	schedule := `{"id":"` + scheduleID + `","code":"S12","spec":{"` + liveBot + `":1}}`
	assignment := `{"id":"` + assignmentID + `","text":"` + secretContent + `"}`
	project := "/api/projects/" + projectID
	bots := `{"bots":[{"id":"` + deletedBot + `","name":"` + secretContent + `"}]}`
	page := `{"messages":[` + message(messageOne) + `,` + message(messageTwo) + `],"has_more":false}`
	record := `{"message_id":"` + messageOne + `","project_id":"` + projectID + `","source":"` + secretContent + `"}`
	out := map[string]string{
		"/api/state":                                        `{"projects":[{"id":"` + projectID + `","bots":[{"id":"` + liveBot + `"}]}]}`,
		"/api/capabilities":                                 `{"capabilities":["one"]}`,
		"/api/model-mode":                                   `{"deprecated":true}`,
		"/api/identity-prefs":                               `{"disabled":[{"host":"local"}]}`,
		"/api/kind-prefs":                                   `{"disabled":[{"host":"local"}]}`,
		"/api/drafts":                                       `{"drafts":[{"text":"` + secretContent + `"}]}`,
		"/api/intents":                                      `{"intents":[]}`,
		"/api/panes":                                        `{"panes":[{"pane_id":"1"}]}`,
		"/api/release-triage":                               `{"rows":[{"kind":"claude","version":"` + versionName + `","verdicts":{"` + secretContent + `":1}}]}`,
		"/api/translate-records":                            `{"records":[` + record + `],"next_before":"2026-01-01T00:00:00Z"}`,
		"/api/bots/update-restart":                          `{"bot_ids":["` + liveBot + `"]}`,
		"/api/supervisor/approvals":                         `{"approvals":[{"id":"` + approvalID + `","decisions":[{"` + lineName + `":1}]}]}`,
		"/api/supervisor/leases":                            `{"leases":[{"resource":"one"}]}`,
		"/api/supervisor/incidents":                         `{"incidents":[{"detail":{"` + lineName + `":"` + secretContent + `"}}]}`,
		"/api/supervisor/evidence":                          `{"messages":[` + message(messageOne) + `],"next_cursor":"[\"9\",\"` + messageOne + `\"]"}`,
		"/api/supervisor/assignments":                       `{"assignments":[` + assignment + `],"next_cursor":"[\"9\",\"` + assignmentID + `\"]"}`,
		"/api/schedules/S12":                                schedule,
		"/api/schedules/s12":                                schedule,
		"/api/schedules/S12/history":                        `{"occurrences":[1]}`,
		project + "/schedules":                              `{"schedules":[` + schedule + `]}`,
		project + "/panes":                                  `{"panes":[{"pane_id":"1"}]}`,
		project + "/deleted-bots":                           bots,
		project + "/lineage":                                `{"sessions":[{"line":"` + lineName + `"}]}`,
		project + "/lineage/stats":                          `{"lines":[{"line":"` + lineName + `"}]}`,
		"/api/schedules/" + scheduleID:                      schedule,
		"/api/schedules/" + scheduleID + "/history":         `{"occurrences":[1]}`,
		"/api/supervisor/assignments/" + assignmentID:       assignment,
		"/api/messages/" + messageOne + "/translate-record": `{"message_id":"` + messageOne + `","record":` + record + `}`,
		"/api/messages/" + messageTwo + "/translate-record": `{"message_id":"` + messageTwo + `","record":null}`,
		"/api/bots/" + liveBot + "/messages":                page,
		"/api/bots/" + deletedBot + "/messages":             page,
	}
	return out
}

type fakeSide struct {
	mu       sync.Mutex
	isGo     bool
	bodies   map[string]string
	override func(w http.ResponseWriter, r *http.Request, nth int) bool
	seen     map[string]int
	methods  map[string]bool
	server   *httptest.Server
}

func newSide(t *testing.T, isGo bool) *fakeSide {
	t.Helper()
	s := &fakeSide{isGo: isGo, bodies: fakeBodies(), seen: map[string]int{}, methods: map[string]bool{}}
	s.server = httptest.NewServer(s)
	t.Cleanup(s.server.Close)
	return s
}

func (s *fakeSide) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.seen {
		n += v
	}
	return n
}

func (s *fakeSide) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.seen[r.RequestURI]++
	nth := s.seen[r.RequestURI]
	s.methods[r.Method] = true
	body, known := s.bodies[r.URL.Path]
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	user := r.Header.Get(tokenHeader) == fakeToken
	if s.isGo && (user || !proxiesStrangers(r.URL.Path)) && !badTranslateLimit(r) {
		w.Header().Set(servedByHeader, servedByGo)
	}
	if s.override != nil && s.override(w, r, nth) {
		return
	}
	switch {
	case !user:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"missing or bad API credential"}`))
	case badLineageID(r):
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("{\"error\":\"bad_request\",\"message\":\"Invalid URL: Invalid UTF-8 in `id`\"}"))
	case badLineageQuery(r):
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad_request","message":"Failed to deserialize query string: invalid query"}`))
	case !known:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
	default:
		_, _ = w.Write([]byte(body))
	}
}

func badLineageID(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/projects/")
	if !ok {
		return false
	}
	var id string
	if s, ok := strings.CutSuffix(rest, "/lineage/stats"); ok {
		id = s
	} else if s, ok := strings.CutSuffix(rest, "/lineage"); ok {
		id = s
	} else {
		return false
	}
	return id != "" && !strings.Contains(id, "/") && !utf8.ValidString(id)
}

func badLineageQuery(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/projects/") || !strings.HasSuffix(r.URL.Path, "/lineage") || strings.HasSuffix(r.URL.Path, "/lineage/stats") {
		return false
	}
	seen := map[string]bool{}
	for _, pair := range strings.Split(r.URL.RawQuery, "&") {
		if pair == "" {
			continue
		}
		rawName, rawValue, _ := strings.Cut(pair, "=")
		name, err1 := url.QueryUnescape(rawName)
		value, err2 := url.QueryUnescape(rawValue)
		if err1 != nil || err2 != nil || !utf8.ValidString(name) || !utf8.ValidString(value) {
			return true
		}
		if (name == "line" || name == "state") && seen[name] {
			return true
		}
		seen[name] = true
	}
	return false
}

func badTranslateLimit(r *http.Request) bool {
	limit := r.URL.Query().Get("limit")
	return r.URL.Path == "/api/translate-records" && r.URL.Query().Has("limit") && (limit == "" || strings.ContainsAny(limit, "-+.abc9"))
}

func proxiesStrangers(path string) bool {
	for _, r := range plan {
		before, after, hasID := strings.Cut(r.pattern, "{id}")
		if path == r.pattern || hasID && strings.HasPrefix(path, before) && strings.HasSuffix(path, after) {
			if path == r.pattern {
				return r.forwardsStranger
			}
			if rest := strings.TrimSuffix(strings.TrimPrefix(path, before), after); !strings.Contains(rest, "/") {
				return r.forwardsStranger
			}
		}
	}
	return false
}

type outcome struct {
	code   int
	stdout string
	stderr string
	raw    string
	rep    report
}

func (o outcome) route(t *testing.T, pattern string) *routeReport {
	t.Helper()
	for _, r := range o.rep.Routes {
		if r.Route == pattern {
			return r
		}
	}
	t.Fatalf("route %s is missing from the report", pattern)
	return nil
}

func tokenDir(t *testing.T, token string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ui-token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runTool(t *testing.T, rust, goSide *fakeSide, extra ...string) outcome {
	t.Helper()
	jsonPath := filepath.Join(t.TempDir(), "report.json")
	args := append([]string{"--rust", rust.server.URL, "--go", goSide.server.URL, "--data-dir", tokenDir(t, fakeToken), "--json-out", jsonPath}, extra...)
	var stdout, stderr bytes.Buffer
	out := outcome{code: run(context.Background(), args, &stdout, &stderr)}
	out.stdout, out.stderr = stdout.String(), stderr.String()
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("no JSON report (exit %d, stderr %q): %v", out.code, out.stderr, err)
	}
	out.raw = string(raw)
	if err := json.Unmarshal(raw, &out.rep); err != nil {
		t.Fatal(err)
	}
	return out
}

func testDiffer(t *testing.T, rust, goSide *fakeSide) *differ {
	t.Helper()
	b := func(s *fakeSide) base {
		u, err := url.Parse(s.server.URL)
		if err != nil {
			t.Fatal(err)
		}
		return base{host: u.Host, port: u.Port()}
	}
	d := newDiffer(newClient(b(rust), fakeToken, 5*time.Second), newClient(b(goSide), fakeToken, 5*time.Second), 5)
	d.retryWait = time.Millisecond
	return d
}

func assertNothingSensitive(t *testing.T, o outcome) {
	t.Helper()
	for where, text := range map[string]string{"stdout": o.stdout, "stderr": o.stderr, "json": o.raw} {
		for _, secret := range sensitive {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains %q", where, secret)
			}
		}
	}
}
