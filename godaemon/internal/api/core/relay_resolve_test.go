package core

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func (e *env) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func resolveEnv(t *testing.T) *env {
	e := newEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('plain', 'p', 'plain', 'claude', 'hp', 't', 'user')")
	return e
}

func (e *env) remoteRun(t *testing.T, bot, agent, pane string) {
	t.Helper()
	e.exec(t, "INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES ('rp-'||?, '/remote/'||?, 'remote', 'mac_builder', 't')", bot, bot)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES (?, 'rp-'||?, ?, 'claude', 'h'||?, 't', 'user')", bot, bot, bot, bot)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('run-'||?, ?, 'running', 'idle', ?, ?, 't')", bot, bot, pane, agent)
}

func (e *env) resolve(target string, headers []string) (int, string) {
	w := e.do(http.MethodGet, "/api/relay/resolve?target="+target, "", headers)
	return w.Code, strings.TrimSpace(w.Body.String())
}

func TestExplicitBotIDResolvesAcrossHostsWithoutRunningTarget(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('remote', '/remote', 'remote', 'mac_builder', 't')")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('rb', 'remote', 'resolve-b', 'claude', 'hrb', 't', 'user')")
	if code, body := e.resolve("bot:rb", asPlain); code != http.StatusOK || body != `{"to_agent":null,"to_bot_id":"rb","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("bot:plain", asPlain); code != http.StatusBadRequest || body != `{"error":"bad_request","message":"relay_self"}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("bot:gone", asPlain); code != http.StatusNotFound || body != `{"error":"not_found","what":"relay target"}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestStoppedProjectMemberNamesResolve(t *testing.T) {
	e := resolveEnv(t)
	if code, body := e.resolve("api", asPlain); code != http.StatusOK || body != `{"to_agent":null,"to_bot_id":"api","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAgentNameResolvesAcrossHosts(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "xr", "agents-manager-xhost-rly", "remote-pane")
	if code, body := e.resolve("agents-manager-xhost-rly", asPlain); code != http.StatusOK || body != `{"to_agent":"agents-manager-xhost-rly","to_bot_id":"xr","to_run_id":"run-xr"}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestBotNameAndPaneIDDoNotResolveAcrossHosts(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "xhost-clash-name", "xhost-clash-agent", "pane-clash")
	for _, target := range []string{"xhost-clash-name", "pane-clash"} {
		if code, _ := e.resolve(target, asPlain); code != http.StatusNotFound {
			t.Fatalf("%s: %d", target, code)
		}
	}
}

func TestPolicyBlockedCandidateResolvesTo403WithReason(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "blocked", "agents-manager-blocked-rly", "pane-blocked")
	e.exec(t, "UPDATE projects SET mode='expert' WHERE id='rp-blocked'")
	e.exec(t, "UPDATE bots SET role='executor' WHERE id='blocked'")
	if code, body := e.resolve("agents-manager-blocked-rly", asPlain); code != http.StatusForbidden || body != `{"error":"forbidden","reason":"expert_cross_project"}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("no-such-agent", asPlain); code != http.StatusNotFound || body != `{"error":"not_found","message":"`+relayChildPendingMessage+`","what":"relay target"}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAgentNameOnTwoHostsIsAmbiguous(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "amb1", "agents-manager-xhost-amb", "pane-amb-1")
	e.remoteRun(t, "amb2", "agents-manager-xhost-amb", "pane-amb-2")
	code, body := e.resolve("agents-manager-xhost-amb", asPlain)
	if code != http.StatusConflict || !strings.Contains(body, `"error":"ambiguous_relay_target"`) || !strings.Contains(body, `{"bot_id":"amb1","name":"amb1"}`) || !strings.Contains(body, `{"bot_id":"amb2","name":"amb2"}`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAJustStartedChildResolvesAfterAnImmediateReconcile(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, started_at) VALUES ('rp', 'plain', 'running', 'idle', 'p0', 'am-relay-parent', 'test', 't')")
	e.f.reconcile = func() {
		e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id) VALUES ('kid', 'p', 'kid', 'claude', 'hk', 't', 'child', 'plain')")
		e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, started_at) VALUES ('rk', 'kid', 'running', 'idle', 'p1', 'am-relay-parent-lastq', 'test', 't')")
	}
	if code, body := e.resolve("am-relay-parent-lastq", asPlain); code != http.StatusOK || body != `{"to_agent":"am-relay-parent-lastq","to_bot_id":"kid","to_run_id":"rk"}` {
		t.Fatalf("%d %s", code, body)
	}
	e.calls(t, "reconcile:local")
	e.f.calls = nil
	if code, _ := e.resolve("other-name", asPlain); code != http.StatusNotFound {
		t.Fatal(code)
	}
	e.calls(t, "")
}

func TestResolveNeedsABotPrincipalAndATarget(t *testing.T) {
	e := resolveEnv(t)
	if code, body := e.resolve("bot:b", asUser); code != http.StatusBadRequest || body != `{"error":"bad_request","message":"relay resolution requires a bot principal"}` {
		t.Fatalf("%d %s", code, body)
	}
	for _, c := range []struct{ path, body string }{
		{"/api/relay/resolve", `{"error":"bad_request","message":"Failed to deserialize query string: missing field ` + "`target`" + `"}`},
		{"/api/relay/resolve?target=a&target=b", `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`target`" + `"}`},
	} {
		if w := e.do(http.MethodGet, c.path, "", asPlain); w.Code != http.StatusBadRequest || w.Body.String() != c.body {
			t.Fatalf("%s: %d %s", c.path, w.Code, w.Body)
		}
	}
}

func member(id string, idle, running bool) expertcluster.Member {
	return expertcluster.Member{ID: id, Kind: "claude", Model: ptr("haiku"), ManagerUse: true, Running: running, Active: running, Idle: idle}
}

func ptr(s string) *string { return &s }

func TestClusterTargetsPickAnIdleMemberOrFallBackToABusyOne(t *testing.T) {
	e := resolveEnv(t)
	if code, body := e.resolve("bot:cluster:haiku", asPlain); code != http.StatusForbidden || body != `{"error":"forbidden","reason":"cluster_manager_only"}` {
		t.Fatalf("%d %s", code, body)
	}
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("b", false, true), member("cx", true, true)}}}
	if code, body := e.resolve("bot:cluster:nope", asPlain); code != http.StatusNotFound || body != `{"error":"not_found","what":"cluster"}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("bot:cluster:haiku", asPlain); code != http.StatusOK || body != `{"cluster":"haiku","cluster_idle":true,"to_agent":null,"to_bot_id":"cx","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
	e.f.clusters[0].Members[1].Idle = false
	if code, body := e.resolve("bot:cluster:haiku", asPlain); code != http.StatusOK || body != `{"cluster":"haiku","cluster_idle":false,"to_agent":null,"to_bot_id":"b","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
	for i := range e.f.clusters[0].Members {
		e.f.clusters[0].Members[i].QuotaBlocked = true
	}
	if code, body := e.resolve("bot:cluster:haiku", asPlain); code != http.StatusForbidden || body != `{"error":"member_not_dispatchable","message":"群集沒有可派工的成員：成員可能已停用或額度不足","sent":false}` {
		t.Fatalf("%d %s", code, body)
	}
	none := expertcluster.ScopeSpecialist(nil)
	e.f.scope = &none
	if code, body := e.resolve("bot:cluster:haiku", asPlain); code != http.StatusForbidden || !strings.Contains(body, `"reason":"cluster_not_dispatchable"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAutoTargetsFilterByTierAndTrack(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	db1 := member("b", true, true)
	db1.Track = ptr("db")
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("api", true, true), db1}}}
	if code, body := e.resolve("bot:auto:nope", asPlain); code != http.StatusBadRequest || body != `{"error":"bad_request","message":"auto tier 必須是 cheap、standard 或 strong"}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("bot:auto:strong", asPlain); code != http.StatusNotFound || body != `{"error":"not_found","what":"auto executor"}` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.resolve("bot:auto:cheap:db", asPlain); code != http.StatusOK || body != `{"cluster":"auto:cheap:db","cluster_idle":true,"to_agent":null,"to_bot_id":"b","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
	for i := range e.f.clusters[0].Members {
		e.f.clusters[0].Members[i].Idle = false
	}
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != http.StatusOK || body != `{"cluster":"auto:cheap","cluster_idle":false,"to_agent":null,"to_bot_id":"api","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestResolveSQLIsRustsWordForWord(t *testing.T) {
	for name, drifted := range map[string]bool{
		"running_candidates": relayRunningCandidatesSQL != "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state='running' AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.host=? AND COALESCE(r.herdr_session,?)=? AND (r.pane_id=? OR r.agent_name=? OR b.name=?)",
		"member_candidates":  relayMemberCandidatesSQL != "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM bots b JOIN projects p ON p.id=b.project_id LEFT JOIN runs r ON r.bot_id=b.id AND r.state='running' WHERE b.project_id=(SELECT project_id FROM bots WHERE id=?) AND b.name=? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL",
		"agent_candidates":   relayAgentCandidatesSQL != "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state='running' AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.agent_name=?",
		"child_pending":      relayChildPendingMessage != "找不到目標；剛啟動的 child 約數秒內會被認領，請稍後重試",
	} {
		if drifted {
			t.Fatalf("%s drifted", name)
		}
	}
	src, err := os.ReadFile("relay_resolve.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"這個群集沒有你可以直接派工的執行者：請改送管理者", "群集沒有可派工的成員：成員可能已停用或額度不足", "沒有可派工的成員：成員可能已停用或額度不足", "auto tier 必須是 cheap、standard 或 strong"} {
		if !strings.Contains(string(src), msg) {
			t.Fatalf("relay_resolve.go no longer has %q", msg)
		}
	}
}

func TestEveryResolvePathAppliesTheRelayPolicy(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "blocked", "agents-manager-blocked-rly", "pane-blocked")
	e.exec(t, "UPDATE projects SET mode='expert' WHERE id='rp-blocked'")
	e.exec(t, "UPDATE bots SET role='executor' WHERE id='blocked'")
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("blocked", true, true), member("cx", false, true)}}}
	const denied = `{"error":"forbidden","reason":"expert_cross_project"}`
	for _, target := range []string{"bot:blocked", "bot:cluster:haiku", "bot:auto:cheap"} {
		if code, body := e.resolve(target, asPlain); code != http.StatusForbidden || body != denied {
			t.Fatalf("%s: %d %s", target, code, body)
		}
	}
}

type relayStub struct {
	relay.Policy
	deny map[string]error
}

func (s relayStub) PromptAllowed(ctx context.Context, from, to string, a relay.Admission) error {
	if err, ok := s.deny[to]; ok {
		return err
	}
	return s.Policy.PromptAllowed(ctx, from, to, a)
}

func (e *env) stubRelay(deny map[string]error) {
	rt := *runtime.Load()
	rt.Policy = relayStub{Policy: rt.Policy, deny: deny}
	runtime.Store(&rt)
}

func TestAnUnavailablePolicyAbortsNameResolutionEvenWithAnAllowedCandidate(t *testing.T) {
	e := resolveEnv(t)
	e.remoteRun(t, "amb1", "agents-manager-xhost-amb", "pane-amb-1")
	e.remoteRun(t, "amb2", "agents-manager-xhost-amb", "pane-amb-2")
	e.stubRelay(map[string]error{"amb2": &relay.PolicyError{Kind: relay.DenyUnavailable, Reason: "db down"}})
	if code, body := e.resolve("agents-manager-xhost-amb", asPlain); code != http.StatusBadGateway {
		t.Fatalf("%d %s", code, body)
	}
	e.stubRelay(map[string]error{"amb2": &relay.PolicyError{Kind: relay.DenyDenied, Reason: "nope"}})
	if code, body := e.resolve("agents-manager-xhost-amb", asPlain); code != http.StatusOK || body != `{"to_agent":"agents-manager-xhost-amb","to_bot_id":"amb1","to_run_id":"run-amb1"}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestARunningMemberFoundByNameIsOneCandidate(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, started_at) VALUES ('ra', 'api', 'running', 'idle', 'pa', 'am-api', 'test', 't')")
	if code, body := e.resolve("api", asPlain); code != http.StatusOK || body != `{"to_agent":"am-api","to_bot_id":"api","to_run_id":"ra"}` {
		t.Fatalf("%d %s", code, body)
	}
}
