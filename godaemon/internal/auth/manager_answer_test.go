package auth

import (
	"net/http"
	"testing"
)

const managerAnswerSeed = `
INSERT INTO projects (id, path, label, created_at, mode, deputy_bot_id) VALUES ('pe', '/tmp/pe', 'E', '2026-01-01T00:00:00Z', 'expert', 'bot-d');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES
  ('bot-m', 'pe', 'm', 'claude', 'tok-m-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'manager'),
  ('bot-e', 'pe', 'e', 'claude', 'tok-e-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'executor'),
  ('bot-d', 'pe', 'd', 'claude', 'tok-d-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'executor'),
  ('bot-ad', 'pe', 'a', 'claude', 'tok-a-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'advisor'),
  ('bot-s', 'pe', 's', 'claude', 'tok-s-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'specialist');
UPDATE bots SET role = 'executor' WHERE id = 'bot-b';
INSERT INTO relay_requests (id, from_bot_id, to_bot_id, client_request_id, prompt_text, attachments_json, redirected_from, state, created_at)
  VALUES ('rr-1', 'bot-e', 'bot-d', 'cr-1', 'hi', '[]', 'bot-m', 'pending', '2026-01-01T00:00:00Z');
`

func TestManagerAnswerAllowDenyRows(t *testing.T) {
	rv := newResolverWith(t, managerAnswerSeed)
	mgr := botHeaders("bot-m", "tok-m-0123456789abcdef0123456789")
	deputy := botHeaders("bot-d", "tok-d-0123456789abcdef0123456789")
	executor := botHeaders("bot-e", "tok-e-0123456789abcdef0123456789")
	advisor := botHeaders("bot-ad", "tok-a-0123456789abcdef0123456789")
	foreign := botHeaders("bot-b", "bot-token-beta-0123456789abcdef00")
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		want    int
	}{
		{"manager answers executor", http.MethodPost, "/api/bots/bot-e/answer-prompt", mgr, http.StatusOK},
		{"manager reads executor question", http.MethodGet, "/api/bots/bot-e/answer-prompt", mgr, http.StatusOK},
		{"deputy answers executor", http.MethodPost, "/api/bots/bot-e/answer-prompt", deputy, http.StatusOK},
		{"manager answers advisor target refused", http.MethodPost, "/api/bots/bot-ad/answer-prompt", mgr, http.StatusForbidden},
		{"manager answers specialist target refused", http.MethodPost, "/api/bots/bot-s/answer-prompt", mgr, http.StatusForbidden},
		{"manager answers foreign executor refused", http.MethodPost, "/api/bots/bot-b/answer-prompt", mgr, http.StatusForbidden},
		{"executor answering refused", http.MethodPost, "/api/bots/bot-d/answer-prompt", executor, http.StatusForbidden},
		{"advisor answering refused", http.MethodPost, "/api/bots/bot-e/answer-prompt", advisor, http.StatusForbidden},
		{"executor self answer refused", http.MethodPost, "/api/bots/bot-e/answer-prompt", executor, http.StatusForbidden},
		{"foreign executor answering refused", http.MethodPost, "/api/bots/bot-e/answer-prompt", foreign, http.StatusForbidden},
		{"user still allowed", http.MethodPost, "/api/bots/bot-e/answer-prompt", userHeaders(), http.StatusOK},
		{"keys route stays user only for manager", http.MethodPost, "/api/bots/bot-e/keys", mgr, http.StatusForbidden},
	}
	for _, tc := range cases {
		if rec := call(rv, tc.method, tc.path, tc.headers); rec.Code != tc.want {
			t.Fatalf("%s: want %d, got %d %s", tc.name, tc.want, rec.Code, rec.Body.String())
		}
	}
}

func TestTheDeputyStopIsRefusedByThePolicyStage(t *testing.T) {
	rv := newResolverWith(t, managerAnswerSeed)
	stop := []string{"api", "bots", "bot-e", "stop"}
	for caller, want := range map[string]bool{"bot-m": true, "bot-d": false, "bot-ad": false} {
		if got, err := rv.managerMayStart(caller, http.MethodPost, stop); err != nil || got != want {
			t.Fatalf("%s: want %v, got %v %v", caller, want, got, err)
		}
	}
	if rec := call(rv, http.MethodPost, "/api/bots/bot-e/stop", botHeaders("bot-d", "tok-d-0123456789abcdef0123456789")); rec.Code != http.StatusForbidden {
		t.Fatalf("deputy stop: want 403, got %d", rec.Code)
	}
}
