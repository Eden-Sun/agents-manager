package expertcluster

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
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

func TestATurboBotStaysInItsConfiguredTier(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t)
	f.exec("UPDATE runs SET runtime_model='claude-fable-5-2' WHERE bot_id IN (?,?,?)", f.e1, f.e2, f.e3)
	f.repick(t, "auto:cheap", f.e1)
}

type turboStarter struct {
	f    rescopeFx
	done chan string
}

func (s turboStarter) StartBot(ctx context.Context, id string) error {
	err := s.f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO runs (id, bot_id, state, agent_status, herdr_session, started_at, runtime_role_policy, runtime_model) VALUES (?,?,'running','idle','test',?,?,'claude-fable-5-2')",
			db.NewULID(), id, db.Now(), s.f.pid+":local:expert:executor")
		return err
	})
	s.done <- id
	return err
}

func TestAWaitingRequestIsClaimedByTheTurboBotStartedForIt(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t)
	starter := turboStarter{f: f, done: make(chan string, 1)}
	f.deps.Starter = starter
	f.exec("DELETE FROM runs WHERE bot_id IN (?,?,?)", f.e1, f.e2, f.e3)
	f.insertRequest("turbo-r", f.mgr, f.spec, "turbo-key", "auto:cheap")
	if got := f.claim("turbo-r", f.spec, "auto:cheap"); got != nil {
		t.Fatal(deref(got))
	}
	select {
	case id := <-starter.done:
		if id != f.e1 {
			t.Fatal(id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nothing was started")
	}
	if got := f.claim("turbo-r", f.spec, "auto:cheap"); deref(got) != f.e1 {
		t.Fatal(deref(got))
	}
}

func TestAFirstPoolFromAnotherTierDoesNotCount(t *testing.T) {
	t.Parallel()
	f, fields := newFirstFx(t)
	f.deps.Rules = func(context.Context) []config.ExecutorRuleCfg {
		return []config.ExecutorRuleCfg{{Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5-6", Fields: *fields}}
	}
	f.exec("UPDATE bots SET model='claude-opus-5-6' WHERE id IN (?,?)", f.e1, f.e2)
	f.exec("UPDATE runs SET runtime_model='claude-sonnet-5-6' WHERE bot_id=?", f.e2)
	f.repick(t, "auto:strong", f.e1)
	fields.Use = ""
	f.repick(t, "auto:strong", f.e1)
	f.exec("UPDATE runs SET runtime_model=NULL WHERE bot_id=?", f.e2)
	f.exec("UPDATE runs SET runtime_model='claude-sonnet-5-6' WHERE bot_id=?", f.e1)
	f.repick(t, "auto:strong", f.e1)
}

func TestAWaitingClusterRequestIgnoresFirst(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t)
	f.exec("UPDATE runs SET runtime_model=? WHERE bot_id=?", firstModel, f.e2)
	f.insertRequest("first-c", f.mgr, f.spec, "cluster-key", "haiku")
	if got := f.claim("first-c", f.spec, "haiku"); deref(got) != f.e1 {
		t.Fatal(deref(got), f.e1, f.e2)
	}
}

func TestARefusedRequestIsNotOfferedToThatBotForTenMinutes(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second)
	clock := &movedClock{at: time.Now().UTC()}
	f.deps.Clock = clock
	claim := func(request, want string) {
		t.Helper()
		f.exec("DELETE FROM relay_requests")
		f.insertRequest(request, f.mgr, f.spec, request, "auto:cheap")
		if got := f.claim(request, f.spec, "auto:cheap"); deref(got) != want {
			t.Fatalf("%s: got %s want %s", request, deref(got), want)
		}
	}
	claim("r1", f.e2)
	f.deps.SkipRefused("r1", f.e2)
	claim("r1", f.e1)
	claim("r2", f.e2)
	f.deps.SkipRefused("r1", f.e1)
	f.deps.SkipRefused("r1", f.e3)
	claim("r1", f.e2)
	f.deps.SkipRefused("r1", f.e2)
	clock.at = clock.at.Add(11 * time.Minute)
	claim("r1", f.e2)
}

type movedClock struct {
	ports.Clock
	at time.Time
}

func (c *movedClock) Now() time.Time { return c.at }

func TestARefusalEndsAfterTenMinutes(t *testing.T) {
	t.Parallel()
	f, _ := newFirstFx(t, second)
	clock := &movedClock{at: time.Now().UTC()}
	f.deps.Clock = clock
	refused := clock.at
	f.deps.SkipRefused("ten-r", f.e2)
	for after, want := range map[time.Duration]string{10*time.Minute - time.Second: f.e1, 10*time.Minute + time.Second: f.e2} {
		clock.at = refused.Add(after)
		f.exec("DELETE FROM relay_requests")
		f.insertRequest("ten-r", f.mgr, f.spec, "ten-key", "auto:cheap")
		if got := f.claim("ten-r", f.spec, "auto:cheap"); deref(got) != want {
			t.Fatalf("after %s: got %s want %s", after, deref(got), want)
		}
	}
}
