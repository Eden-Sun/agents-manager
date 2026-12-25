package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

const scheduleReadSeed = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id, managed_by) VALUES
  ('sched-owner', 'pa', 'owner', 'claude', 'tok-so-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user'),
  ('trusted', 'pa', 'trusted', 'claude', 'tok-tr-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user'),
  ('trusted-agm', 'pb', 'trusted-agm', 'claude', 'tok-ta-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user'),
  ('kid', 'pb', 'a-kid', 'claude', 'tok-k1-0123456789abcdef012345678', '2026-01-01T00:00:00Z', 'bot-a', 'child'),
  ('grandkid', 'pb', 'a-kid-kid', 'claude', 'tok-k2-0123456789abcdef012345678', '2026-01-01T00:00:00Z', 'kid', 'child'),
  ('foreign-kid', 'pa', 'b-kid', 'claude', 'tok-k3-0123456789abcdef012345678', '2026-01-01T00:00:00Z', 'bot-b', 'child'),
  ('agm', 'pb', 'agm', 'claude', 'tok-am-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user'),
  ('agm-kid', 'pb', 'agm-kid', 'claude', 'tok-ak-0123456789abcdef012345678', '2026-01-01T00:00:00Z', 'agm', 'child'),
  ('responder', 'pb', 'responder', 'claude', 'tok-re-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user'),
  ('operator', 'pb', 'operator', 'claude', 'tok-op-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, 'user');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('trusted', 'trusted', '/tmp/t', '2026-01-01T00:00:00Z'), ('trusted-agm', 'trusted', '/tmp/ta', '2026-01-01T00:00:00Z');
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'agm', 'pb', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO supervisor_roles (role, bot_id, project_id, cwd, created_at, updated_at) VALUES ('responder', 'responder', 'pb', '/tmp', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at, code_no) VALUES
  ('sch-read', 'pa', 'sched-owner', 'n', 'p', 'daily', 'UTC', '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 41);
`

var scheduleReads = []string{"/api/projects/pa/schedules", "/api/schedules/sch-read", "/api/schedules/S41", "/api/schedules/s41", "/api/schedules/sch-read/history", "/api/schedules/S41/history"}

func scheduleResolver(t *testing.T) (Resolver, func(id string) map[string]string) {
	t.Helper()
	rv := withFleet(newResolverWith(t, scheduleReadSeed), "operator", "trusted-agm")
	return rv, func(id string) map[string]string {
		var token string
		if err := rv.DB.QueryRow("SELECT hook_token FROM bots WHERE id = ?", id).Scan(&token); err != nil {
			t.Fatal(err)
		}
		return botHeaders(id, token)
	}
}

func TestSchedulesAreReadByTheHomeProjectAndTheFleetOnly(t *testing.T) {
	rv, as := scheduleResolver(t)
	for id, want := range map[string]int{
		"bot-a": http.StatusOK, "sched-owner": http.StatusOK,
		"bot-b": http.StatusForbidden, "trusted": http.StatusForbidden, "trusted-agm": http.StatusForbidden, "bot-r": http.StatusForbidden,
		"kid": http.StatusOK, "grandkid": http.StatusOK, "foreign-kid": http.StatusForbidden, "agm-kid": http.StatusForbidden,
		"agm": http.StatusOK, "responder": http.StatusOK, "operator": http.StatusOK,
	} {
		for _, path := range scheduleReads {
			if rec := call(rv, http.MethodGet, path, as(id)); rec.Code != want {
				t.Errorf("%s GET %s = %d %s, want %d", id, path, rec.Code, rec.Body, want)
			}
		}
	}
	for _, path := range scheduleReads {
		if rec := call(rv, http.MethodGet, path, userHeaders()); rec.Code != http.StatusOK {
			t.Errorf("user GET %s = %d", path, rec.Code)
		}
	}
}

func TestAnUnknownScheduleIsRefusedWithoutSayingItDoesNotExist(t *testing.T) {
	rv, as := scheduleResolver(t)
	for _, id := range []string{"bot-a", "bot-b"} {
		for _, path := range []string{"/api/schedules/does-not-exist", "/api/schedules/S42", "/api/schedules/S042/history", "/api/schedules/S0"} {
			if rec := call(rv, http.MethodGet, path, as(id)); rec.Code != http.StatusForbidden {
				t.Errorf("%s GET %s = %d", id, path, rec.Code)
			}
		}
	}
}

func TestNoBotWritesSchedulesExceptAgmAndFleetPatchTiming(t *testing.T) {
	rv, as := scheduleResolver(t)
	for _, c := range [][2]string{
		{http.MethodPost, "/api/projects/pa/schedules"}, {http.MethodPost, "/api/projects/pa/schedules/rebind"},
		{http.MethodDelete, "/api/schedules/sch-read"}, {http.MethodPost, "/api/schedules/sch-read/run"},
	} {
		for _, id := range []string{"bot-a", "sched-owner", "kid", "agm", "responder", "operator"} {
			if rec := call(rv, c[0], c[1], as(id)); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d %s", id, c[0], c[1], rec.Code, rec.Body)
			}
		}
		if rec := call(rv, c[0], c[1], userHeaders()); rec.Code != http.StatusOK {
			t.Errorf("user %s %s = %d", c[0], c[1], rec.Code)
		}
	}
	for _, id := range []string{"agm", "responder", "operator"} {
		if rec := call(rv, http.MethodPatch, "/api/schedules/sch-read", as(id)); rec.Code != http.StatusOK {
			t.Errorf("%s PATCH = %d %s, want allowed", id, rec.Code, rec.Body)
		}
	}
	for _, id := range []string{"bot-a", "sched-owner", "kid"} {
		if rec := call(rv, http.MethodPatch, "/api/schedules/sch-read", as(id)); rec.Code != http.StatusForbidden {
			t.Errorf("%s PATCH = %d %s, want forbidden", id, rec.Code, rec.Body)
		}
	}
	if rec := call(rv, http.MethodPatch, "/api/schedules/sch-read", userHeaders()); rec.Code != http.StatusOK {
		t.Errorf("user PATCH = %d", rec.Code)
	}
}

func TestFleetOperatorPatchesSchedulesOnlyWhenListedAndEligible(t *testing.T) {
	rv := newResolverWith(t, scheduleReadSeed+`
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role, deleted_at) VALUES
  ('unlisted-mgr', 'pa', 'unlisted-mgr', 'claude', 'tok-um-0123456789abcdef012345678', '2026-01-01T00:00:00Z', 'manager', NULL),
  ('gone-op', 'pb', 'gone-op', 'claude', 'tok-go-0123456789abcdef012345678', '2026-01-01T00:00:00Z', NULL, '2026-01-02T00:00:00Z');
`)
	rv = withFleet(rv, "operator", "unlisted-nobody", "kid", "trusted-agm", "gone-op")
	as := func(id string) map[string]string {
		var token string
		if err := rv.DB.QueryRow("SELECT hook_token FROM bots WHERE id = ?", id).Scan(&token); err != nil {
			t.Fatal(err)
		}
		return botHeaders(id, token)
	}
	for _, path := range []string{"/api/schedules/sch-read", "/api/schedules/S41"} {
		if rec := call(rv, http.MethodPatch, path, as("operator")); rec.Code != http.StatusOK {
			t.Errorf("operator PATCH %s = %d %s", path, rec.Code, rec.Body)
		}
		for _, id := range []string{"unlisted-mgr", "kid", "trusted-agm", "gone-op"} {
			if rec := call(rv, http.MethodPatch, path, as(id)); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
				t.Errorf("%s PATCH %s = %d %s, want refused", id, path, rec.Code, rec.Body)
			}
		}
	}
	for _, c := range [][2]string{
		{http.MethodDelete, "/api/schedules/sch-read"}, {http.MethodPost, "/api/schedules/sch-read/run"},
		{http.MethodPost, "/api/projects/pa/schedules"}, {http.MethodPost, "/api/projects/pa/schedules/rebind"},
		{http.MethodGet, "/api/schedules/holidays"},
		{http.MethodPost, "/api/bots/bot-a/base-snapshot"},
	} {
		if rec := call(rv, c[0], c[1], as("operator")); rec.Code == http.StatusOK {
			t.Errorf("operator %s %s = 200, want refused", c[0], c[1])
		}
	}
	u := &url.URL{Path: "/api/schedules/sch-read"}
	segs := []string{"api", "schedules", "sch-read"}
	for id, want := range map[string]bool{"operator": true, "kid": false, "trusted-agm": false, "gone-op": false, "unlisted-mgr": false} {
		if ok, err := rv.agmExceptionAllows(t.Context(), id, http.MethodPatch, u, segs); err != nil || ok != want {
			t.Errorf("%s exception = %v %v, want %v", id, ok, err, want)
		}
	}
	if err := rv.DB.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, err := rv.agmExceptionAllows(t.Context(), "operator", http.MethodPatch, u, segs); err == nil || ok {
		t.Errorf("failing lookup = %v %v, want a refusal with an error", ok, err)
	}
}

func TestAChildCredentialReadsOnlyItsParentsProject(t *testing.T) {
	rv, _ := scheduleResolver(t)
	for parent, want := range map[string]bool{"bot-a": true, "bot-b": false, "agm": false, "operator": false, "trusted": false} {
		for _, path := range scheduleReads {
			rej := rv.childCheck(Principal{Kind: Child, ParentBotID: parent, ChildID: "kid"}, httptest.NewRequest(http.MethodGet, path, nil))
			if (rej == nil) != want || (rej != nil && rej.Status != http.StatusForbidden) {
				t.Errorf("child of %s GET %s: %+v", parent, path, rej)
			}
		}
	}
}
