package core

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeBots struct {
	mu         sync.Mutex
	started    []ports.StartOpts
	restarted  []ports.StartOpts
	stopHad    bool
	woke       bool
	runID      string
	err        error
	apiRes     APIStartResult
	apiErr     error
	apiModes   []APIStartMode
	joined     *string
	finished   []*string
	forcedDone int
}

func (f *fakeBots) StartBotWith(_ context.Context, _ string, o ports.StartOpts) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, o)
	return f.runID, f.err
}

func (f *fakeBots) RestartBotWith(_ context.Context, _ string, o ports.StartOpts) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarted = append(f.restarted, o)
	return f.runID, f.err
}

func (f *fakeBots) StopBot(context.Context, string) (bool, error) { return f.stopHad, f.err }

func (f *fakeBots) WakeIdleSleep(context.Context, string, string) (bool, error) { return f.woke, nil }

func (f *fakeBots) APINativeStart(_ context.Context, _ string, m APIStartMode) (APIStartResult, error) {
	f.apiModes = append(f.apiModes, m)
	return f.apiRes, f.apiErr
}

func (f *fakeBots) AdmitRestart(context.Context, string, ports.StartOpts) (*string, func(*string)) {
	return f.joined, func(id *string) { f.finished = append(f.finished, id) }
}

func (f *fakeBots) ForcedRestartDone(context.Context, string) { f.forcedDone++ }

func (e *env) lifecycle() *fakeBots {
	f := &fakeBots{runID: "r-new"}
	e.rt.Bots = f
	return f
}

func (e *env) newRun(id, botID, extra string) {
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','idle','2026-01-01T00:00:00.000Z')", id, botID)
	if extra != "" {
		e.exec("UPDATE runs SET "+extra+" WHERE id=?", id)
	}
}

func TestLifecycleSQLMatchesRustVerbatim(t *testing.T) {
	api, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{forkedSessionSQL, resumeOutcomeSQL, childRestartError} {
		if !strings.Contains(string(api), stmt) {
			t.Errorf("drifted: %s", stmt)
		}
	}
}

func TestResumeOptionsFollowTheQuery(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		q    startQuery
		want string
		bad  string
	}{
		{startQuery{}, "native", ""},
		{startQuery{resume: s(" ")}, "native", ""},
		{startQuery{session: s("abc")}, "", "`session` needs `resume=native` or `resume=fork`"},
		{startQuery{resume: s("fresh")}, "fresh", ""},
		{startQuery{resume: s("fresh"), session: s("x")}, "", "`session` needs `resume=native` or `resume=fork`"},
		{startQuery{resume: s("native"), session: s("a b")}, "", "`session` must be a plain session id"},
		{startQuery{resume: s("native"), session: s("abc")}, "required:abc", ""},
		{startQuery{resume: s("fork")}, "", "`resume=fork` requires `session`"},
		{startQuery{resume: s("fork"), session: s("s1")}, "fork:s1", ""},
		{startQuery{resume: s("later")}, "", "unknown resume mode `later` (only `native`, `fresh`, or `fork`)"},
	}
	for i, c := range cases {
		o, err := resumeOpts(c.q)
		if c.bad != "" {
			if lc := wantLc(t, err, ports.LcBad, ""); lc.Message != c.bad {
				t.Errorf("%d: %q", i, lc.Message)
			}
			continue
		}
		var got string
		switch {
		case o.ForkSession != nil:
			got = "fork:" + *o.ForkSession
		case o.ResumeRequired:
			got = "required:" + strOr(o.ResumeSession)
		case o.ResumeNative:
			got = "native"
		default:
			got = "fresh"
		}
		if got != c.want {
			t.Errorf("%d: %s, want %s", i, got, c.want)
		}
	}
}

func TestStartReportsTheResumeOutcome(t *testing.T) {
	e := newEnv(t)
	f := e.lifecycle()
	e.userBot("b1", "alfa")
	e.newRun("r-new", "b1", "native_session_id='s-9', resume_outcome='verified'")
	out, err := e.call(user, startBotRoute, "POST", "/api/bots/b1/start", "")
	if err != nil || out["resumed"] != true || out["session_id"] != "s-9" || out["resume_outcome"] != "verified" || !f.started[0].ResumeNative {
		t.Fatalf("%v %v", out, err)
	}
	e.exec("UPDATE runs SET resume_outcome='mismatch' WHERE id='r-new'")
	out, _ = e.call(user, startBotRoute, "POST", "/api/bots/b1/start", "")
	if out["resumed"] != false || out["session_id"] != nil {
		t.Fatal(out)
	}
	e.exec("UPDATE runs SET resume_outcome=NULL, resume_session_id='pend' WHERE id='r-new'")
	out, _ = e.call(user, startBotRoute, "POST", "/api/bots/b1/start", "")
	if out["resumed"] != true || out["session_id"] != "pend" {
		t.Fatal(out)
	}
	out, _ = e.call(user, startBotRoute, "POST", "/api/bots/b1/start?resume=fresh", "")
	if len(out) != 1 || out["run_id"] != "r-new" {
		t.Fatal(out)
	}
	out, _ = e.call(user, startBotRoute, "POST", "/api/bots/b1/start?resume=fork&session=s-9", "")
	if out["forked"] != true || out["session_id"] != "s-9" {
		t.Fatal(out)
	}
}

func TestAnIdleSleepingBotIsWokenInsteadOfStarted(t *testing.T) {
	e := newEnv(t)
	f := e.lifecycle()
	e.userBot("b1", "alfa")
	f.woke = true
	out, err := e.call(user, startBotRoute, "POST", "/api/bots/b1/start", "")
	if err != nil || out["run_id"] != nil || out["resumed"] != false || len(f.started) != 0 {
		t.Fatalf("%v %v", out, err)
	}
}

func TestAChildIsNeverStartedOrRestartedHere(t *testing.T) {
	e := newEnv(t)
	e.lifecycle()
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	for _, h := range []handlerFunc{startBotRoute, restartBotRoute} {
		_, err := e.call(user, h, "POST", "/api/bots/k1/x", "")
		lc := wantLc(t, err, ports.LcConflict, "child_restart_forbidden")
		if lc.Body["parent_bot_id"] != "b1" {
			t.Fatal(lc.Body)
		}
	}
}

func TestRestartCoalescesAndChecksTheExpectedRun(t *testing.T) {
	e := newEnv(t)
	f := e.lifecycle()
	e.userBot("b1", "alfa")
	e.newRun("r-new", "b1", "")
	_, err := e.call(user, restartBotRoute, "POST", "/api/bots/b1/restart?expected_run_id=r1", "")
	wantLc(t, err, ports.LcBad, "")
	_, err = e.call(user, restartBotRoute, "POST", "/api/bots/b1/restart?resume=native&expected_run_id=r1", "")
	lc := wantLc(t, err, ports.LcConflict, "cannot_resume")
	if lc.Body["resume_reason"] != "no_session_id" || f.forcedDone != 0 {
		t.Fatal(lc.Body)
	}
	out, err := e.call(user, restartBotRoute, "POST", "/api/bots/b1/restart", "")
	if err != nil || out["run_id"] != "r-new" || f.forcedDone != 1 || *f.finished[len(f.finished)-1] != "r-new" {
		t.Fatalf("%v %v", out, err)
	}
	joined := "r-new"
	f.joined = &joined
	out, _ = e.call(user, restartBotRoute, "POST", "/api/bots/b1/restart", "")
	if out["coalesced"] != true || len(f.restarted) != 2 {
		t.Fatal(out)
	}
	f.joined = nil
	f.err = conflict("busy", nil)
	_, err = e.call(user, restartBotRoute, "POST", "/api/bots/b1/restart", "")
	wantLc(t, err, ports.LcConflict, "busy")
	if f.finished[len(f.finished)-1] != nil {
		t.Fatal("a failed lead releases the waiters")
	}
}

func TestStopAnswers204WhenNothingWasRunning(t *testing.T) {
	e := newEnv(t)
	f := e.lifecycle()
	_, err := e.call(user, stopBotRoute, "POST", "/api/bots/b1/stop", "")
	if err != errNoContent {
		t.Fatal(err)
	}
	f.stopHad = true
	out, err := e.call(user, stopBotRoute, "POST", "/api/bots/b1/stop", "")
	if err != nil || len(out) != 0 {
		t.Fatal(out, err)
	}
}

func TestAPIBotsStartNativelyAndOnlyTheUserStartsFresh(t *testing.T) {
	e := newEnv(t)
	f := e.lifecycle()
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,created_at) VALUES ('ab','p1','ab','claude-api','t','user','2026-01-01T00:00:00.000Z')")
	f.apiRes = APIStartResult{RunID: "ar", Resumed: true}
	out, err := e.call(user, startBotRoute, "POST", "/api/bots/ab/start", "")
	if err != nil || out["run_id"] != "ar" || out["resumed"] != true || f.apiModes[0].Fresh {
		t.Fatalf("%v %v", out, err)
	}
	for q, msg := range map[string]string{
		"resume=fork&session=s":                  "api_fork_unsupported",
		"resume=native&session=s":                "api_native_session_override_unsupported",
		"resume=fresh":                           "api_fresh_target_required",
		"resume=fresh&api_expected_session_id=s": "api_fresh_target_required",
		"api_expected_generation=2":              "api_fresh_target_requires_fresh",
	} {
		_, err := e.call(user, startBotRoute, "POST", "/api/bots/ab/start?"+q, "")
		if lc := wantLc(t, err, ports.LcBad, ""); lc.Message != msg {
			t.Errorf("%s: %s", q, lc.Message)
		}
	}
	agm := e.agm()
	_, err = e.call(asBot(agm), startBotRoute, "POST", "/api/bots/ab/start?resume=fresh&api_expected_session_id=s&api_expected_generation=2", "")
	wantLc(t, err, ports.LcForbidden, "user_only")
	if _, err := e.call(user, startBotRoute, "POST", "/api/bots/ab/start?resume=fresh&api_expected_session_id=s-1&api_expected_generation=2", ""); err != nil {
		t.Fatal(err)
	}
	if m := f.apiModes[1]; !m.Fresh || m.SessionID != "s-1" || m.Generation != 2 {
		t.Fatal(m)
	}
	f.apiErr = &APIStartError{Kind: APIStartModelChanged, From: "a", To: "b"}
	_, err = e.call(user, startBotRoute, "POST", "/api/bots/ab/start", "")
	lc := wantLc(t, err, ports.LcConflict, "api_model_changed")
	if lc.Body["checkpoint_model"] != "a" || lc.Body["current_model"] != "b" {
		t.Fatal(lc.Body)
	}
	f.apiErr = &APIStartError{Kind: APIStartUnconfirmed}
	_, err = e.call(user, startBotRoute, "POST", "/api/bots/ab/start", "")
	if lc := wantLc(t, err, ports.LcUpstream, ""); lc.Message != "api_native_start_unconfirmed" {
		t.Fatal(lc.Message)
	}
}

func TestStopOverHTTPIs204AndAPlainBotIsRefused(t *testing.T) {
	e, up := routedEnv(t)
	cur := *current.Load()
	f := &fakeBots{}
	cur.Bots = f
	Configure(cur)
	if w := send(http.MethodPost, "/api/bots/b1/stop", "", userHeaders()); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	e.bot("b-plain", "plain", "plain-tok")
	for _, p := range []string{"/api/bots/b1/start", "/api/bots/b1/restart", "/api/bots/b1/stop"} {
		if w := send(http.MethodPost, p, "", botHeaders("b-plain", "plain-tok")); w.Code != http.StatusForbidden {
			t.Errorf("%s = %d %s", p, w.Code, w.Body)
		}
	}
	if up.hits != 0 {
		t.Fatal(up.hits)
	}
}
