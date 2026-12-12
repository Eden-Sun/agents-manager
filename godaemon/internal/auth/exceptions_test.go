package auth

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

const exceptionSeed = `
INSERT INTO projects (id, path, label, created_at, mode) VALUES ('pe', '/tmp/pe', 'E', '2026-01-01T00:00:00Z', 'expert');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES
  ('bot-m', 'pe', 'm', 'claude', 'tok-m-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'manager'),
  ('bot-e', 'pe', 'e', 'claude', 'tok-e-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'executor'),
  ('bot-f', 'pa', 'f', 'claude', 'tok-f-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', NULL),
  ('bot-p', 'pa', 'p', 'claude', 'tok-p-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', NULL);
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'bot-p', 'pa', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-a', 'bot-a', '2026-01-01T00:00:00Z');
INSERT INTO turns (id, conversation_id, origin, status, created_at) VALUES ('t-q', 'conv-a', 'external', 'queued', '2026-01-01T00:00:00Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at, relay_unverified, keep_warm, relay_from)
  VALUES ('m-1', 'conv-a', 't-q', 'user', 'hi', 'web', 0, '2026-01-01T00:00:00Z', 0, 0, 'bot-b');
`

func withFleet(rv Resolver, ids ...string) Resolver {
	rv.FleetOperators = func(context.Context) []string { return ids }
	return rv
}

func TestFleetOperatorReachesOtherProjectsOnlyWhenListed(t *testing.T) {
	rv := withFleet(newResolverWith(t, exceptionSeed), "bot-f")
	if rec := call(rv, "PATCH", "/api/projects/pb", botHeaders("bot-f", "tok-f-0123456789abcdef0123456789")); rec.Code != http.StatusOK {
		t.Fatalf("listed fleet operator PATCH project: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "POST", "/api/bots/bot-b/start", botHeaders("bot-f", "tok-f-0123456789abcdef0123456789")); rec.Code != http.StatusOK {
		t.Fatalf("listed fleet operator start bot-b: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	unlisted := newResolverWith(t, exceptionSeed)
	if rec := call(unlisted, "PATCH", "/api/projects/pb", botHeaders("bot-f", "tok-f-0123456789abcdef0123456789")); rec.Code != http.StatusForbidden {
		t.Fatalf("unlisted fleet operator PATCH project: want 403, got %d", rec.Code)
	}
}

func TestExpertManagerReachesItsMembersBaseSnapshot(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	mgr := botHeaders("bot-m", "tok-m-0123456789abcdef0123456789")
	if rec := call(rv, "GET", "/api/bots/bot-e/base-snapshot", mgr); rec.Code != http.StatusOK {
		t.Fatalf("manager reads member base-snapshot: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "GET", "/api/bots/bot-b/base-snapshot", mgr); rec.Code != http.StatusForbidden {
		t.Fatalf("manager reads foreign base-snapshot: want 403, got %d", rec.Code)
	}
}

func TestAGMRoleBotPassesTheGate(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	if rec := call(rv, "GET", "/api/supervisor/state", botHeaders("bot-p", "tok-p-0123456789abcdef0123456789")); rec.Code != http.StatusOK {
		t.Fatalf("AGM role bot on gated route: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "GET", "/api/supervisor/state", botHeaders("bot-a", botToken)); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "role_required") {
		t.Fatalf("plain bot on gated route: want role_required, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSenderMayWithdrawItsOwnQueuedRelay(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	if rec := call(rv, "POST", "/api/turns/t-q/withdraw", botHeaders("bot-b", otherToken)); rec.Code != http.StatusOK {
		t.Fatalf("sender withdraws its queued relay: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "POST", "/api/turns/t-q/withdraw", botHeaders("bot-f", "tok-f-0123456789abcdef0123456789")); rec.Code != http.StatusForbidden {
		t.Fatalf("non-sender withdraws: want 403, got %d", rec.Code)
	}
	if rec := call(rv, "POST", "/api/turns/t-q/withdraw", botHeaders("bot-p", "tok-p-0123456789abcdef0123456789")); rec.Code != http.StatusForbidden {
		t.Fatalf("AGM withdraws a relay turn it did not send: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "POST", "/api/turns/t-q/withdraw", userHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("user withdraws a relay turn: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestScheduleReadIsLimitedToTheHomeProject(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	if rec := call(rv, "GET", "/api/projects/pa/schedules", botHeaders("bot-a", botToken)); rec.Code != http.StatusOK {
		t.Fatalf("own project schedules: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "GET", "/api/projects/pb/schedules", botHeaders("bot-a", botToken)); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign project schedules: want 403, got %d", rec.Code)
	}
}

func TestDirListAndQuestionTranslateAreUserOnlyEvenForAGM(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	agm := botHeaders("bot-p", "tok-p-0123456789abcdef0123456789")
	plain := botHeaders("bot-a", botToken)
	for _, tc := range []struct {
		method, path string
		headers      map[string]string
	}{
		{"GET", "/api/fs/dirs", agm},
		{"GET", "/api/fs/dirs", plain},
		{"POST", "/api/pending-questions/translate", agm},
		{"POST", "/api/pending-questions/translate", plain},
	} {
		rec := call(rv, tc.method, tc.path, tc.headers)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"user_only"`) {
			t.Errorf("%s %s: want 403 user_only, got %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if rec := call(rv, "GET", "/api/fs/dirs", userHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("user GET /api/fs/dirs: want 200, got %d", rec.Code)
	}
}

func TestCredentialRotateIsUserOnlyEvenForAGM(t *testing.T) {
	rv := newResolverWith(t, exceptionSeed)
	agm := botHeaders("bot-p", "tok-p-0123456789abcdef0123456789")
	plain := botHeaders("bot-a", botToken)
	for name, headers := range map[string]map[string]string{"agm": agm, "plain": plain} {
		rec := call(rv, "POST", "/api/bots/bot-a/credential/rotate", headers)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"user_only"`) {
			t.Errorf("%s POST /api/bots/bot-a/credential/rotate: want 403 user_only, got %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := call(rv, "POST", "/api/bots/bot-a/credential/rotate", userHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("user POST /api/bots/bot-a/credential/rotate: want 200, got %d", rec.Code)
	}
}
