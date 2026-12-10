package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type noQuotas struct{}

func (noQuotas) Get(string) (qm.Quota, bool) { return qm.Quota{}, false }

type noIdentities struct{}

func (noIdentities) IdentityForHost(string, string) (qm.IdentityCfg, bool) {
	return qm.IdentityCfg{}, false
}
func (noIdentities) HostToolsDetected(string) bool { return true }

type noFiveHour struct{}

func (noFiveHour) NoFiveHour(string) bool { return false }

func memberEnv(t *testing.T, senderRole string, switchOn bool) (*tenv, *Runtime) {
	e := resolveEnv(t)
	on := 0
	if switchOn {
		on = 1
	}
	e.exec(t, "UPDATE projects SET mode='expert', specialist_dispatch=? WHERE id='p'", on)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role) VALUES ('mgr','p','start-manager','claude','hm','t','user',?), ('wk','p','start-worker','claude','hw','t','user','executor')", senderRole)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, runtime_role_policy) VALUES ('rm','mgr','running','idle','pm','am','t',?)", "p:local:expert:"+senderRole)
	rt := current.Load()
	rt.Cluster = &expertcluster.Deps{Store: e.store, Quotas: noQuotas{}, Identities: noIdentities{}, FiveHour: noFiveHour{}, Deputy: &relay.Deps{Store: e.store, Locks: relay.NewLocks()}}
	e.f.start = func(bot string) error {
		e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r-'||?, ?, 'running', 'idle', 'p-'||?, 'a-'||?, 't')", bot, bot, bot, bot)
		return nil
	}
	return e, rt
}

func lcOf(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("%v", err)
	}
	return lc
}

func TestAStoppedDisabledMemberHasAnExplanatoryError(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	e.exec(t, "UPDATE bots SET manager_use=0 WHERE id='wk'")
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Kind != ports.LcForbidden || lc.Body["error"] != "member_not_dispatchable" || lc.Body["message"] != "start-worker 未啟動，且無法自動啟動：成員已停用（manager_use=false）" || lc.Body["sent"] != false {
		t.Fatalf("%+v", lc)
	}
	e.calls(t, "")
}

func TestAStoppedMemberIsStartedForASpecialistWhenTheDispatchSwitchIsOn(t *testing.T) {
	e, rt := memberEnv(t, "specialist", true)
	if err := ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"); err != nil {
		t.Fatal(err)
	}
	if run, _ := rt.activeRun(context.Background(), "wk"); run == nil || run.State != "running" {
		t.Fatalf("%+v", run)
	}
	e.calls(t, "start:wk")
}

func TestAStoppedMemberIsNotStartedForASpecialistWhenTheSwitchIsOff(t *testing.T) {
	e, rt := memberEnv(t, "specialist", false)
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Kind != ports.LcConflict || lc.Body["error"] != "member_stopped" || !strings.Contains(lc.Body["message"].(string), "管理者") || lc.Body["message"] != "start-worker 未啟動，且無法自動啟動："+memberOutOfScope {
		t.Fatalf("%+v", lc)
	}
	if run, _ := rt.activeRun(context.Background(), "wk"); run != nil {
		t.Fatal("not started")
	}
	e.calls(t, "")
}

func TestAStoppedMemberOutsideTheSpecialistScopeIsNotStarted(t *testing.T) {
	e, rt := memberEnv(t, "specialist", true)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role) VALUES ('adv2','p','scope-advisor','claude','ha2','t','user','advisor')")
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "adv2"))
	if lc.Kind != ports.LcConflict || lc.Body["error"] != "member_stopped" {
		t.Fatalf("%+v", lc)
	}
	e.calls(t, "")
}

func TestAnExistingStartIsWaitedUntilReady(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	defer func(p time.Duration) { memberPoll = p }(memberPoll)
	memberPoll = 10 * time.Millisecond
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rw','wk','starting','unknown','pw','aw','t')")
	go func() {
		time.Sleep(100 * time.Millisecond)
		e.exec(t, "UPDATE runs SET state='running', agent_status='idle' WHERE id='rw'")
	}()
	if err := ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"); err != nil {
		t.Fatal(err)
	}
	e.calls(t, "")
}

func TestAStartFailureIsReturnedToTheCaller(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	e.f.start = func(string) error { return &ports.LcError{Kind: ports.LcNotFound, Message: "identity"} }
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Kind != ports.LcUnavailable || lc.Body["error"] != "member_start_failed" || lc.Body["message"] != `start-worker 無法自動啟動：Ok(Ok(Err("NotFound(\"identity\")")))` || lc.Body["sent"] != false {
		t.Fatalf("%+v", lc)
	}
	e.f.start = func(string) error {
		return ports.NewLcConflict("kind_disabled", map[string]any{"host": "local", "kind": "claude"})
	}
	lc = lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Body["message"] != `start-worker 無法自動啟動：Ok(Ok(Err("Conflict(Object {\"error\": String(\"conflict\"), \"host\": String(\"local\"), \"kind\": String(\"claude\"), \"reason\": String(\"kind_disabled\")})")))` {
		t.Fatalf("%v", lc.Body["message"])
	}
	e.calls(t, "start:wk,start:wk")
}

func TestAStartThatOutlivesTheWaitIsATimeoutAndTheRunEndingIsAFailure(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	defer func(w, p time.Duration) { memberWait, memberPoll = w, p }(memberWait, memberPoll)
	memberWait, memberPoll = 80*time.Millisecond, 10*time.Millisecond
	var once sync.Once
	started := make(chan struct{})
	e.f.start = func(bot string) error {
		once.Do(func() {
			e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rs', ?, 'starting', 'unknown', 'ps', 'as', 't')", bot)
			close(started)
		})
		return nil
	}
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Kind != ports.LcUnavailable || lc.Body["error"] != "member_start_timeout" || lc.Body["message"] != "start-worker 自動啟動等待就緒逾時；啟動可能仍在進行" {
		t.Fatalf("%+v", lc)
	}
	<-started
	e.exec(t, "UPDATE runs SET state='stopped', ended_at='t' WHERE id='rs'")
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rs2', 'wk', 'starting', 'unknown', 'ps2', 'as2', 't')")
	go func() {
		time.Sleep(30 * time.Millisecond)
		e.exec(t, "UPDATE runs SET state='stopped', ended_at='t' WHERE id='rs2'")
	}()
	lc = lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Body["error"] != "member_start_failed" || !strings.Contains(lc.Body["message"].(string), memberRunEnded) {
		t.Fatalf("%+v", lc)
	}
}

func TestMemberReadinessRefusesTargetsThatAreNotTopLevelExpertMembers(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rb','b','running','idle','pb','ab','t')")
	if err := ensureRelayMemberReady(context.Background(), rt, "mgr", "b"); err != nil {
		t.Fatal("a running target needs nothing")
	}
	for _, c := range []struct{ setup, target, reason string }{
		{"UPDATE bots SET role=NULL WHERE id='wk'", "wk", "目標不是可派工的頂層成員"},
		{"UPDATE bots SET role='executor', managed_by='child' WHERE id='wk'", "wk", "目標不是可派工的頂層成員"},
		{"UPDATE bots SET role=NULL WHERE id='api'", "api", "目標不是可派工的頂層成員"},
	} {
		e.exec(t, c.setup)
		lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", c.target))
		if lc.Body["error"] != "member_stopped" || !strings.HasSuffix(lc.Body["message"].(string), c.reason) {
			t.Fatalf("%s: %+v", c.setup, lc)
		}
	}
	e.exec(t, "UPDATE bots SET managed_by='user' WHERE id='wk'")
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rx','wk','stopping','idle','px','ax','t')")
	if lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk")); lc.Body["message"] != "start-worker 未啟動，且無法自動啟動：成員正在停止" {
		t.Fatalf("%+v", lc)
	}
	e.exec(t, "UPDATE projects SET mode='parent_child' WHERE id='p'")
	if lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk")); !strings.HasSuffix(lc.Body["message"].(string), "不屬於同一個專家專案") {
		t.Fatalf("%+v", lc)
	}
	if lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "ghost")); lc.Kind != ports.LcNotFound || lc.Message != "relay target" {
		t.Fatalf("%+v", lc)
	}
	if lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "ghost", "wk")); lc.Kind != ports.LcNotFound || lc.Message != "relay sender" {
		t.Fatalf("%+v", lc)
	}
	e.calls(t, "")
}

func TestAStartedMemberIsStillCheckedAgainstTheRelayPolicy(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	e.f.start = func(bot string) error {
		e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r-wk','wk','running','idle','p-wk','a-wk','t')")
		e.exec(t, "UPDATE bots SET role='scheduler' WHERE id='wk'")
		return nil
	}
	lc := lcOf(t, ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"))
	if lc.Kind != ports.LcForbidden || !strings.Contains(fmt.Sprint(lc.Body), "schedule_bot_not_dispatchable") {
		t.Fatalf("%+v", lc)
	}
}

func TestAStartedMemberIsReadyOnlyOnceItsAgentIsIdle(t *testing.T) {
	e, rt := memberEnv(t, "manager", true)
	defer func(p time.Duration) { memberPoll = p }(memberPoll)
	memberPoll = 10 * time.Millisecond
	var idle atomic.Bool
	e.f.start = func(bot string) error {
		e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r-wk','wk','running','working','p-wk','a-wk','t')")
		go func() {
			time.Sleep(100 * time.Millisecond)
			idle.Store(true)
			e.exec(t, "UPDATE runs SET agent_status='idle' WHERE id='r-wk'")
		}()
		return nil
	}
	if err := ensureRelayMemberReady(context.Background(), rt, "mgr", "wk"); err != nil {
		t.Fatal(err)
	}
	if !idle.Load() {
		t.Fatal("a working agent is not ready yet")
	}
}
