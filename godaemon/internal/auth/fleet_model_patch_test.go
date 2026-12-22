package auth

import (
	"context"
	"net/http"
	"testing"
)

const sharedFleetSeed = `
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-e', 'restricted', '/tmp/e', '2026-01-01T00:00:00Z');
`

func TestFleetOperatorMayPatchItselfAndSharedBotsOnly(t *testing.T) {
	rv := withFleet(newResolverWith(t, exceptionSeed+sharedFleetSeed), "bot-f")
	fleet := botHeaders("bot-f", "tok-f-0123456789abcdef0123456789")
	for _, path := range []string{"/api/bots/bot-f", "/api/bots/bot-e"} {
		if rec := call(rv, "PATCH", path, fleet); rec.Code != http.StatusOK {
			t.Errorf("fleet operator PATCH %s: want 200, got %d %s", path, rec.Code, rec.Body.String())
		}
		if rec := call(rv, "PATCH", path, botHeaders("bot-a", botToken)); rec.Code != http.StatusForbidden {
			t.Errorf("plain bot PATCH %s: want 403, got %d", path, rec.Code)
		}
		if rec := call(rv, "DELETE", path, fleet); rec.Code != http.StatusForbidden {
			t.Errorf("fleet operator DELETE %s: want 403, got %d", path, rec.Code)
		}
	}
	if rec := call(rv, "POST", "/api/bots/bot-e/stop", fleet); rec.Code != http.StatusForbidden {
		t.Errorf("fleet operator stops a shared bot: want 403, got %d", rec.Code)
	}
	unlisted := newResolverWith(t, exceptionSeed)
	if rec := call(unlisted, "PATCH", "/api/bots/bot-f", fleet); rec.Code != http.StatusForbidden {
		t.Errorf("unlisted bot PATCH itself: want 403, got %d", rec.Code)
	}
	for caller, want := range map[string]map[string]bool{"bot-f": {"bot-f": true, "bot-e": true, "bot-b": false}, "bot-p": {"bot-p": false, "bot-e": false}} {
		for target, limited := range want {
			got, err := rv.ModelOnlyPatch(context.Background(), caller, target)
			if err != nil || got != limited {
				t.Errorf("ModelOnlyPatch(%s, %s) = %v %v, want %v", caller, target, got, err, limited)
			}
		}
	}
}
