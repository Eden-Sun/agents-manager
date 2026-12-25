package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestLiveFleetOperatorPatchesAnotherProjectsScheduleTimingOnly(t *testing.T) {
	opts := liveFixture(t)
	cfg := "[server]\nlisten='127.0.0.1:45678'\n[agents]\nfleet_operators=['sf-fleet']\n"
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	for _, stmt := range []string{
		"INSERT INTO projects(id,path,label,host,created_at) VALUES('sf-a','/tmp/sf-a','sf-a','local','2026-01-01T00:00:00.000Z'),('sf-b','/tmp/sf-b','sf-b','local','2026-01-01T00:00:00.000Z')",
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,role) VALUES('sf-fleet','sf-b','sf-fleet','claude','sf-token','2026-01-01T00:00:00.000Z','user',NULL),('sf-sched','sf-a','sf-sched','claude','sf-other','2026-01-01T00:00:00.000Z','user','scheduler')",
		`INSERT INTO schedules(id,code_no,project_id,bot_id,mode,tz,name,prompt,spec_json,next_due,enabled,generation,created_at,updated_at) VALUES('sf-s',41,'sf-a','sf-sched','daily','UTC','n','p','{"mode":"daily","time":"08:55"}','2099-01-01T08:55:00.000Z',1,1,'2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')`,
	} {
		if _, err := c.conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	c.state.Startup.SetReady(true)
	handler := c.liveHandler(fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	patch := func(key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:45678/api/schedules/"+key, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-AM-Bot-Id", "sf-fleet")
		r.Header.Set("X-AM-Bot-Token", "sf-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for _, body := range []string{`{"prompt":"x"}`, `{"bot_id":"sf-fleet"}`, `{"name":"x"}`} {
		if w := patch("sf-s", body); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
			t.Fatalf("%s = %d %s, want 403 user_only", body, w.Code, w.Body)
		}
	}
	for _, step := range []struct {
		key     string
		enabled int
	}{{"sf-s", 0}, {"S41", 1}, {"sf-s", 0}} {
		logs.Reset()
		if w := patch(step.key, fmt.Sprintf(`{"enabled":%t}`, step.enabled == 1)); w.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", step.key, w.Code, w.Body)
		}
		var got int
		if err := c.conn.QueryRow("SELECT enabled FROM schedules WHERE id='sf-s'").Scan(&got); err != nil || got != step.enabled {
			t.Fatalf("PATCH %s stored enabled=%d (%v), want %d", step.key, got, err, step.enabled)
		}
		for _, want := range []string{"agm schedule patch applied", "bot_id=sf-fleet", "code=S41"} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("PATCH %s audit line missing %q:\n%s", step.key, want, logs.String())
			}
		}
	}
	var prompt, name, bot string
	var enabled int
	if err := c.conn.QueryRow("SELECT prompt,name,bot_id,enabled FROM schedules WHERE id='sf-s'").Scan(&prompt, &name, &bot, &enabled); err != nil {
		t.Fatal(err)
	}
	if prompt != "p" || name != "n" || bot != "sf-sched" || enabled != 0 {
		t.Fatalf("stored prompt=%s name=%s bot=%s enabled=%d", prompt, name, bot, enabled)
	}
}
