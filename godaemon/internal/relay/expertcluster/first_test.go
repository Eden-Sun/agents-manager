package expertcluster

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const firstModel = "claude-haiku-4-5"

func newFirstFx(t *testing.T, firsts ...func(rescopeFx) string) (rescopeFx, *config.ExecutorRuleFields) {
	t.Helper()
	f := newRescopeFx(t)
	fields := &config.ExecutorRuleFields{Use: config.RuleUseFirst}
	f.deps.Rules = func(context.Context) []config.ExecutorRuleCfg {
		return []config.ExecutorRuleCfg{{Key: "claude", Pool: config.PoolMain, Model: firstModel, Fields: *fields}}
	}
	f.deps.Menu = menuMap{f.pid: {f.e1: 0, f.e2: 1, f.e3: 2}}
	for _, pick := range firsts {
		f.exec("UPDATE bots SET model=? WHERE id=?", firstModel, pick(f))
	}
	run := f.fakeRun(f.e3)
	f.exec("UPDATE runs SET state='running', agent_status='idle', runtime_role_policy=? WHERE id=?", f.pid+":local:expert:executor", run)
	for _, id := range []string{f.e1, f.e2, f.e3} {
		f.status(id, "idle")
	}
	return f, fields
}

func second(f rescopeFx) string { return f.e2 }
func third(f rescopeFx) string  { return f.e3 }

func (f rescopeFx) repick(t *testing.T, selector, want string) {
	t.Helper()
	f.exec("DELETE FROM relay_requests")
	f.insertRequest("first-r", f.mgr, f.spec, "first-key", selector)
	if got := f.claim("first-r", f.spec, selector); got == nil || *got != want {
		t.Fatalf("%s picked %s, want %s (e1 %s e2 %s e3 %s)", selector, deref(got), want, f.e1, f.e2, f.e3)
	}
}

func TestAFirstPoolBeatsMenuPositionWhenAWaitingRequestIsPickedAgain(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second)
	f.repick(t, "auto:cheap", f.e2)
}

func TestTrackBeatsFirst(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, third)
	f.exec("UPDATE bots SET track='db' WHERE id=?", f.e2)
	f.repick(t, "auto:cheap:db", f.e2)
	f.repick(t, "auto:cheap", f.e3)
}

func TestABlockedOrBusyFirstBotIsPassedOverAtOnce(t *testing.T) {
	t.Parallel()
	f, fields := newFirstFx(t, second)
	fields.DenyModels = []string{firstModel}
	f.repick(t, "auto:cheap", f.e1)
	fields.DenyModels = nil
	f.status(f.e2, "working")
	f.repick(t, "auto:cheap", f.e1)
}

func TestTwoFirstPoolsKeepTheOrderOfToday(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second, third)
	f.repick(t, "auto:cheap", f.e2)
}

func TestUnreadableRulesKeepTheOrderOfToday(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second)
	f.deps.Rules = func(context.Context) []config.ExecutorRuleCfg { return nil }
	f.repick(t, "auto:cheap", f.e1)
}

func TestAClusterPickIgnoresFirst(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second)
	members, err := f.deps.ProjectExecutors(f.ctx, f.pid)
	if err != nil {
		t.Fatal(err)
	}
	if got := (Cluster{Members: members}).PickBest(nil); got == nil || got.ID != f.e1 {
		t.Fatal(got)
	}
}

func TestFirstBeatsMenuContextAndIdleTime(t *testing.T) {
	t.Parallel()
	low, high, menu0, menu1 := 10.0, 90.0, 0, 1
	earlier, later := "2027-01-01T00:00:00Z", "2027-01-01T01:00:00Z"
	idle := Member{ManagerUse: true, Running: true, Active: true, Idle: true}
	other, first := idle, idle
	other.ID, other.MenuPos, other.ContextPct, other.Since = "a", &menu0, &low, &later
	first.ID, first.MenuPos, first.ContextPct, first.Since, first.First = "b", &menu1, &high, &earlier, true
	if got := PickAutoMember([]Member{other, first}, nil); got.ID != "b" {
		t.Fatal(got.ID)
	}
}

func TestAStoppedFirstBotIsNotStartedWhileAnotherIsIdle(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, third)
	f.exec("DELETE FROM runs WHERE bot_id=?", f.e3)
	f.repick(t, "auto:cheap", f.e1)
}
