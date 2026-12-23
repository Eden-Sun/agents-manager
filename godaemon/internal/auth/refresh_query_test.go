package auth

import (
	"net/http"
	"testing"
)

const refreshRoleSeed = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-p', 'pa', 'p', 'claude', 'bot-token-patrol-0123456789abcdef', '2026-01-01T00:00:00Z');
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'bot-p', 'pa', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`

func TestARepeatedRefreshKeyCannotSlipPastTheUserOrAgmGate(t *testing.T) {
	rv := newResolverWith(t, refreshRoleSeed)
	patrol := botHeaders("bot-p", "bot-token-patrol-0123456789abcdef")
	for _, base := range []string{"/api/quota", "/api/models"} {
		for _, q := range []string{
			"refresh=1",
			"refresh=0&refresh=1",
			"refresh=1&refresh=0",
			"refresh=&refresh=true",
			"refresh=no&x=1&refresh=+yes+",
			"refresh=0&%72efresh=%31",
		} {
			target := base + "?kind=claude&" + q
			if rec := call(rv, "GET", target, botHeaders("bot-a", botToken)); rec.Code != http.StatusForbidden || rec.Body.String() != bodyUserOnly {
				t.Fatalf("ordinary bot GET %s = %d %s, want 403 user_only", target, rec.Code, rec.Body.String())
			}
			if rec := call(rv, "GET", target, patrol); rec.Code != http.StatusOK {
				t.Fatalf("role bot GET %s = %d %s", target, rec.Code, rec.Body.String())
			}
			if rec := call(rv, "GET", target, userHeaders()); rec.Code != http.StatusOK {
				t.Fatalf("user GET %s = %d %s", target, rec.Code, rec.Body.String())
			}
		}
		for _, q := range []string{"", "refresh=0", "refresh=0&refresh=no", "refreshx=1", "refresh=1%zz", "refresh=1;"} {
			target := base + "?kind=claude&" + q
			if rec := call(rv, "GET", target, botHeaders("bot-a", botToken)); rec.Code != http.StatusOK {
				t.Fatalf("ordinary bot plain read GET %s = %d %s", target, rec.Code, rec.Body.String())
			}
		}
	}
}
