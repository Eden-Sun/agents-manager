package auth

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

const managerInterruptSeed = managerAnswerSeed + `
INSERT INTO projects (id, path, label, created_at, mode) VALUES ('pc', '/tmp/pc', 'C', '2026-01-01T00:00:00Z', 'parent_child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role, managed_by, parent_bot_id, deleted_at, manager_use) VALUES
  ('bot-m2', 'pe', 'm2', 'claude', 'tok-m2', 't', 'manager', 'user', NULL, NULL, 1),
  ('bot-off', 'pe', 'off', 'claude', 'tok-off', 't', 'executor', 'user', NULL, NULL, 0),
  ('bot-api', 'pe', 'api', 'claude-api', 'tok-api', 't', 'executor', 'user', NULL, NULL, 1),
  ('bot-oai', 'pe', 'oai', 'openai-api', 'tok-oai', 't', 'executor', 'user', NULL, NULL, 1),
  ('bot-sh', 'pe', 'sh', 'claude', 'tok-sh', 't', 'executor', 'user', NULL, NULL, 1),
  ('bot-agm', 'pe', 'agm', 'claude', 'tok-agm', 't', 'executor', 'user', NULL, NULL, 1),
  ('bot-gone', 'pe', 'gone', 'claude', 'tok-gone', 't', 'executor', 'user', NULL, 't', 1),
  ('bot-kid', 'pe', 'kid', 'claude', 'tok-kid', 't', 'executor', 'child', 'bot-e', NULL, 1),
  ('bot-mkid', 'pe', 'mkid', 'claude', 'tok-mkid', 't', 'executor', 'child', 'bot-m', NULL, 1),
  ('bot-none', 'pe', 'none', 'claude', 'tok-none', 't', NULL, 'user', NULL, NULL, 1),
  ('bot-cm', 'pc', 'cm', 'claude', 'tok-cm-0123456789abcdef0123456789', 't', 'manager', 'user', NULL, NULL, 1),
  ('bot-ce', 'pc', 'ce', 'claude', 'tok-ce', 't', 'executor', 'user', NULL, NULL, 1);
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'bot-agm', 'pe', 't', 't');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-sh', 'trusted', '/tmp/w', 't');
`

func TestAnExpertManagerInterruptsOnlyItsProjectsExecutors(t *testing.T) {
	rv := newResolverWith(t, managerInterruptSeed)
	mgr := botHeaders("bot-m", "tok-m-0123456789abcdef0123456789")
	for target, want := range map[string]int{
		"bot-e": http.StatusOK, "bot-d": http.StatusOK, "bot-off": http.StatusOK,
		"bot-ad": http.StatusForbidden, "bot-s": http.StatusForbidden, "bot-m2": http.StatusForbidden, "bot-m": http.StatusForbidden,
		"bot-agm": http.StatusForbidden, "bot-api": http.StatusForbidden, "bot-oai": http.StatusForbidden, "bot-sh": http.StatusForbidden,
		"bot-b": http.StatusForbidden, "bot-ce": http.StatusForbidden, "bot-gone": http.StatusForbidden,
		"bot-kid": http.StatusForbidden, "bot-mkid": http.StatusForbidden, "bot-none": http.StatusForbidden,
	} {
		rec := call(rv, http.MethodPost, "/api/bots/"+target+"/interrupt", mgr)
		if rec.Code != want {
			t.Errorf("%s: want %d, got %d %s", target, want, rec.Code, rec.Body.String())
		}
		if reason := rec.Body.String(); want != http.StatusOK && !strings.Contains(reason, `"user_only"`) && !strings.Contains(reason, `"bot_resource_scope"`) {
			t.Errorf("%s: refused with %s", target, reason)
		}
	}
	for _, path := range []string{"keys", "rewind", "compact", "abort", "interrupt/x"} {
		if rec := call(rv, http.MethodPost, "/api/bots/bot-e/"+path, mgr); rec.Code == http.StatusOK {
			t.Errorf("%s was opened as well", path)
		}
	}
}

func TestNobodyElseInterruptsAnExecutor(t *testing.T) {
	rv := newResolverWith(t, managerInterruptSeed)
	for name, c := range map[string]struct{ id, token, target string }{
		"deputy, which may not stop either": {"bot-d", "tok-d-0123456789abcdef0123456789", "bot-e"},
		"executor":                          {"bot-e", "tok-e-0123456789abcdef0123456789", "bot-d"},
		"the executor itself":               {"bot-e", "tok-e-0123456789abcdef0123456789", "bot-e"},
		"advisor":                           {"bot-ad", "tok-a-0123456789abcdef0123456789", "bot-e"},
		"specialist":                        {"bot-s", "tok-s-0123456789abcdef0123456789", "bot-e"},
		"another project's bot":             {"bot-b", "bot-token-beta-0123456789abcdef00", "bot-e"},
		"manager outside expert mode":       {"bot-cm", "tok-cm-0123456789abcdef0123456789", "bot-ce"},
	} {
		if rec := call(rv, http.MethodPost, "/api/bots/"+c.target+"/interrupt", botHeaders(c.id, c.token)); rec.Code != http.StatusForbidden {
			t.Errorf("%s: want 403, got %d", name, rec.Code)
		}
	}
	if rec := call(rv, http.MethodPost, "/api/bots/bot-e/interrupt", userHeaders()); rec.Code != http.StatusOK {
		t.Errorf("user: %d", rec.Code)
	}
}

func TestTheManagersInterruptIsLoggedWithBothBotsOnly(t *testing.T) {
	rv := newResolverWith(t, managerInterruptSeed)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	call(rv, http.MethodPost, "/api/bots/bot-ad/interrupt", botHeaders("bot-m", "tok-m-0123456789abcdef0123456789"))
	call(rv, http.MethodPost, "/api/bots/bot-e/interrupt", botHeaders("bot-m", "tok-m-0123456789abcdef0123456789"))
	got := strings.TrimSpace(logs.String())
	if strings.Count(got, "\n") != 0 || !strings.HasSuffix(got, `msg="manager interrupt allowed" caller=bot-m target_bot=bot-e`) {
		t.Fatal(got)
	}
}
