package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const heldBotsSeed = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('cx1','p','cx-held','codex','h2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('cx2','p','cx-idle','codex','h3','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','cx1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','cx2','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold) VALUES ('t1','c1','web','queued','pending','go','t','{}');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('t2','c2','web','queued','pending','go','t');
`

func TestGetQuotaNamesTheCodexBotsHeldByTheLimit(t *testing.T) {
	w := l12Core(t, heldBotsSeed)
	defer l12Stop(t, w)
	w.run.quotaStore.Set(qm.LocalHost, "codex", qm.Quota{})
	const tok = "held-bots-ui-token"
	deps.Configure(deps.Deps{DB: w.core.conn, DataDir: w.core.opts.dataDir, UIToken: auth.Fixed(tok), Standalone: true,
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })})
	t.Cleanup(deps.Reset)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/quota", nil)
	req.Header.Set("X-AM-Token", tok)
	rec := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/quota = %d %s", rec.Code, rec.Body)
	}
	var body struct {
		Kinds map[string]map[string]any `json:"kinds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	cell := body.Kinds[qm.QuotaKey(qm.LocalHost, "codex")]
	raw, _ := cell["held_bots"].([]any)
	var names []string
	for _, n := range raw {
		s, _ := n.(string)
		names = append(names, s)
	}
	if !slices.Equal(names, []string{"cx-held"}) {
		t.Fatalf("codex held_bots = %q, want [cx-held]; cell = %v", names, cell)
	}
	for key, other := range body.Kinds {
		if _, ok := other["held_bots"]; ok && key != qm.QuotaKey(qm.LocalHost, "codex") {
			t.Fatalf("held_bots leaked onto %s", key)
		}
	}
}
