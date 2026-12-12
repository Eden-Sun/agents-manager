package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func reloadRoute(t *testing.T, send func(string, string, http.Header) *httptest.ResponseRecorder, path string) map[string]any {
	t.Helper()
	w := send(http.MethodGet, path, userHeader())
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestWiredTimeZoneGETReloadsManualEdits(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "cclass")
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	before := c.deny.Calls()
	path := c.hosts.cfg.Path()
	if err := os.WriteFile(path, []byte("[agents]\nuser_time_zone='America/New_York'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := reloadRoute(t, send, "/api/settings/time-zone")["time_zone"]; got != "America/New_York" {
		t.Fatalf("time zone: %v", got)
	}
	if err := os.WriteFile(path, []byte("[agents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := reloadRoute(t, send, "/api/settings/time-zone")["time_zone"]; got != "America/New_York" {
		t.Fatalf("bad edit: %v", got)
	}
	if err := os.WriteFile(path, []byte("[agents]\nuser_time_zone='Asia/Tokyo'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := reloadRoute(t, send, "/api/settings/time-zone")["time_zone"]; got != "Asia/Tokyo" {
		t.Fatalf("repaired: %v", got)
	}
	if *hits != 0 || c.deny.Calls() != before {
		t.Fatalf("external calls: %d, %d", *hits, c.deny.Calls()-before)
	}
}

func TestWiredAutoUpdateGETReloadsManualEdits(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "cclass")
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	before := c.deny.Calls()
	path := c.hosts.cfg.Path()
	if err := os.WriteFile(path, []byte("[updates]\nauto=['codex']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := reloadRoute(t, send, "/api/settings/auto-update")
	if got["codex"] != true || got["claude"] != false {
		t.Fatalf("auto update: %v", got)
	}
	if err := os.WriteFile(path, []byte("[updates]\nauto=['claude']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got = reloadRoute(t, send, "/api/settings/auto-update")
	if got["codex"] != false || got["claude"] != true {
		t.Fatalf("updated: %v", got)
	}
	if *hits != 0 || c.deny.Calls() != before {
		t.Fatalf("external calls: %d, %d", *hits, c.deny.Calls()-before)
	}
}

func TestWiredAIRefreshSharesChangelogSettings(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "ai-api")
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	before := c.deny.Calls()
	path := c.hosts.cfg.Path()
	raw := "[changelog_translate]\nenabled=true\nauto=false\nmodel='claude-sonnet-5-5'\neffort='high'\nmax_per_hour=7\n"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.ai.config.fresh(t.Context()); !ok {
		t.Fatal("AI refresh failed")
	}
	cfg, ok := c.ai.config.base()
	if !ok {
		t.Fatal("missing config")
	}
	s := cfg.ChangelogTranslate
	if !s.Enabled || !s.Auto || s.Model != "claude-sonnet-5-5" || s.Effort != "high" || s.MaxPerHour != 7 {
		t.Fatalf("changelog: %+v", s)
	}
	body := reloadRoute(t, send, "/api/changelog/translation?kind=fake&to=fake")
	if body["enabled"] != true {
		t.Fatalf("changelog route: %v", body)
	}
	if *hits != 0 || c.deny.Calls() != before {
		t.Fatalf("external calls: %d, %d", *hits, c.deny.Calls()-before)
	}
}

