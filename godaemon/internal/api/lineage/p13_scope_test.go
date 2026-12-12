package lineage_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const p13Claim = `{"line":"web","mode":"fork"}`

func p13Setup(t *testing.T, extra ...string) fx {
	t.Helper()
	fixture := seed + `
INSERT INTO projects(id,path,label,created_at,mode) VALUES
 ('family','/test/family','Family','t','parent_child');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role,managed_by,parent_bot_id) VALUES
 ('deputy','p1','Deputy','claude','fake-deputy','t','advisor','user',NULL),
 ('patrol','p1','Patrol','claude','fake-patrol','t','advisor','user',NULL),
 ('responder','p1','Responder','claude','fake-responder','t','advisor','user',NULL),
 ('top','family','Top','claude','fake-top','t',NULL,'user',NULL),
 ('kid','family','Kid','claude','fake-kid','t',NULL,'child','top');
INSERT INTO supervisors(id,bot_id,project_id,created_at,updated_at) VALUES ('AGM','patrol','p1','t','t');
INSERT INTO supervisor_roles(role,bot_id,project_id,created_at,updated_at) VALUES ('responder','responder','p1','t','t');
UPDATE projects SET deputy_bot_id='deputy' WHERE id='p1';
INSERT INTO lineage_sessions(id,project_id,line,session_id,state,created_at,updated_at) VALUES
 ('p13-expert','p1','web','expert-session','checkpoint','t','t'),
 ('p13-family','family','web','family-session','checkpoint','t','t');
CREATE TABLE p13_writes (kind TEXT);
`
	for _, table := range []string{"lineage_sessions", "lineage_claims"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			fixture += "CREATE TRIGGER p13_" + table + "_" + op + " AFTER " + op + " ON " + table +
				" BEGIN INSERT INTO p13_writes VALUES ('" + op + "'); END;\n"
		}
	}
	for _, stmt := range extra {
		fixture += stmt + ";\n"
	}
	return setupWithSeed(t, fixture)
}

func p13Writes(t *testing.T) int {
	t.Helper()
	var n int
	if err := deps.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM p13_writes").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func p13Bot(id, secret string) []string {
	return []string{"X-AM-Token", "", "X-AM-Bot-Id", id, "X-AM-Bot-Token", secret}
}

func p13Deny(t *testing.T, f fx, method, path, body, field, reason string, headers ...string) {
	t.Helper()
	before := p13Writes(t)
	status, out, _ := f.do(method, path, body, headers...)
	if status != http.StatusForbidden || out[field] != reason {
		t.Errorf("%s %s = %d %v, want 403 with %s=%s", method, path, status, out, field, reason)
	}
	if got := p13Writes(t); got != before || len(*f.forwarded) != 0 {
		t.Errorf("denied request wrote %d rows or forwarded %v", got-before, *f.forwarded)
	}
}

func p13ClaimAs(t *testing.T, f fx, project, bot, secret, checkpoint string) {
	t.Helper()
	before := p13Writes(t)
	status, body, _ := f.do(http.MethodPost, project+"/lineage/claim", p13Claim, p13Bot(bot, secret)...)
	if status != http.StatusOK {
		t.Fatalf("claim as %s = %d %v", bot, status, body)
	}
	want(t, body, "claim.holder_bot_id", bot, "claim.mode", "fork", "checkpoint.session_id", checkpoint)
	var holder string
	id, ok := at(body, "claim.id").(string)
	if !ok || id == "" {
		t.Fatalf("claim id missing from %v", body)
	}
	if err := deps.DB().QueryRowContext(t.Context(), "SELECT holder_bot_id FROM lineage_claims WHERE id=? AND project_id=?", id, project).Scan(&holder); err != nil || holder != bot {
		t.Errorf("persisted holder = %q, %v, want %q", holder, err, bot)
	}
	if got := p13Writes(t); got != before+1 || len(*f.forwarded) != 0 {
		t.Errorf("claim wrote %d rows or forwarded %v", got-before, *f.forwarded)
	}
}

func TestLineageClaimsRecordAuthorizedBotsAndRejectOtherPrincipals(t *testing.T) {
	f := p13Setup(t)
	for _, tc := range []struct{ name, project, bot, secret, checkpoint string }{
		{"manager", "p1", "mgr", "tok", "expert-session"},
		{"agm_patrol", "p1", "patrol", "fake-patrol", "expert-session"},
		{"agm_responder", "p1", "responder", "fake-responder", "expert-session"},
		{"top_level_bot", "family", "top", "fake-top", "family-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p13ClaimAs(t, f, tc.project, tc.bot, tc.secret, tc.checkpoint)
		})
	}
	for _, tc := range []struct{ name, project, bot, secret, reason string }{
		{"ordinary_expert_bot", "p1", "cx", "tok2", "role_required"},
		{"child_bot_token", "family", "kid", "fake-kid", "role_required"},
		{"cross_project_manager", "family", "mgr", "tok", "bot_resource_scope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p13Deny(t, f, http.MethodPost, tc.project+"/lineage/claim", p13Claim, "reason", tc.reason, p13Bot(tc.bot, tc.secret)...)
		})
	}
	t.Run("parent_link_even_if_user_managed", func(t *testing.T) {
		f := p13Setup(t, "UPDATE bots SET managed_by='user' WHERE id='kid'")
		p13Deny(t, f, http.MethodPost, "family/lineage/claim", p13Claim, "reason", "role_required", p13Bot("kid", "fake-kid")...)
	})
	t.Run("child_management_even_without_parent_link", func(t *testing.T) {
		f := p13Setup(t, "UPDATE bots SET parent_bot_id=NULL WHERE id='kid'")
		p13Deny(t, f, http.MethodPost, "family/lineage/claim", p13Claim, "reason", "role_required", p13Bot("kid", "fake-kid")...)
	})
}

func TestLineageDeputyMayClaimOnlyWhileHandlingAnOpenRedirect(t *testing.T) {
	const relay = `INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,redirected_from)
VALUES ('p13-request','cx','deputy','p13-client','example','[]',%s,'t',%s)`
	for _, tc := range []struct {
		name, state, redirected string
		designated, allowed     bool
	}{
		{"no_request", "", "", true, false},
		{"ordinary_pending", "'pending'", "NULL", true, false},
		{"redirected_pending", "'pending'", "'mgr'", true, true},
		{"redirected_delivered", "'delivered'", "'mgr'", true, true},
		{"redirected_answered", "'answered'", "'mgr'", true, false},
		{"no_longer_designated", "'pending'", "'mgr'", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fixture []string
			if tc.state != "" {
				fixture = append(fixture, fmt.Sprintf(relay, tc.state, tc.redirected))
			}
			if !tc.designated {
				fixture = append(fixture, "UPDATE projects SET deputy_bot_id=NULL WHERE id='p1'")
			}
			f := p13Setup(t, fixture...)
			if tc.allowed {
				p13ClaimAs(t, f, "p1", "deputy", "fake-deputy", "expert-session")
			} else {
				p13Deny(t, f, http.MethodPost, "p1/lineage/claim", p13Claim, "reason", "role_required", p13Bot("deputy", "fake-deputy")...)
			}
		})
	}
}

type p13ChildAuth struct{}

func (p13ChildAuth) ChildAuthWired() bool { return true }

func (p13ChildAuth) AuthenticateChild(_ context.Context, spawn, secret string) (string, string, int) {
	if spawn != "fake-spawn" || secret != "fake-proof" {
		return "", "", http.StatusUnauthorized
	}
	return "kid", "top", 0
}

func TestChildCredentialsCannotClaimLineage(t *testing.T) {
	f := p13Setup(t)
	deps.SetChildAuthenticator(p13ChildAuth{})
	p13Deny(t, f, http.MethodPost, "family/lineage/claim", p13Claim, "error", "child_scope_denied",
		"X-AM-Token", "", "X-AM-Child-Spawn-Id", "fake-spawn", "X-AM-Child-Token", "fake-proof")
}

func TestBotReadsLineageInGoWithTheGroupEnabled(t *testing.T) {
	f := p13Setup(t)
	for _, tc := range []struct{ path, list, key string }{
		{"lineage?line=web", "sessions", "session_id"},
		{"lineage/stats", "lines", "checkpoint.session_id"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			status, out, _ := f.do(http.MethodGet, "p1/"+tc.path, "", p13Bot("cx", "tok2")...)
			if status != http.StatusOK {
				t.Fatalf("own-project GET = %d %v", status, out)
			}
			rows, ok := out[tc.list].([]any)
			if !ok || len(rows) != 1 {
				t.Fatalf("own-project rows = %v", out)
			}
			row, ok := rows[0].(map[string]any)
			if !ok {
				t.Fatalf("own-project row = %v", rows[0])
			}
			want(t, row, tc.key, "expert-session")
			p13Deny(t, f, http.MethodGet, "family/"+tc.path, "", "reason", "bot_resource_scope", p13Bot("mgr", "tok")...)
		})
	}
	if got := p13Writes(t); got != 0 {
		t.Errorf("lineage GET wrote %d rows", got)
	}
}

func TestInvalidLastAPIAtIsRejectedWithoutWritingLineage(t *testing.T) {
	for _, path := range []string{"p1/lineage", "p1/lineage/advance"} {
		t.Run(path, func(t *testing.T) {
			f := p13Setup(t)
			status, out, _ := f.do(http.MethodPost, path, `{"line":"web","session_id":"new-session","last_api_at":"yesterday"}`)
			if got := p13Writes(t); got != 0 || len(*f.forwarded) != 0 {
				t.Errorf("bad input wrote %d rows or forwarded %v", got, *f.forwarded)
			}
			if status != http.StatusBadRequest {
				t.Fatalf("invalid last_api_at = %d %v, want 400", status, out)
			}
			want(t, out, "error", "bad_request", "reason", "invalid_lineage_field", "field", "last_api_at", "message", "RFC 3339 timestamp")
		})
	}
}
