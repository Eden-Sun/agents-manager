package start

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type watchedGate struct {
	mu     sync.Mutex
	held   atomic.Bool
	asked  atomic.Int32
	onLock func(nth int)
}

func (g *watchedGate) Lock() {
	nth := int(g.asked.Add(1))
	if g.onLock != nil {
		g.onLock(nth)
	}
	g.mu.Lock()
	g.held.Store(true)
}

func (g *watchedGate) Unlock() {
	g.held.Store(false)
	g.mu.Unlock()
}

func TestTheHostGateCoversPaneAndLaunchButNotTheWaitForTheAgentToBeReady(t *testing.T) {
	e := newEnv(t, "")
	gate := &watchedGate{}
	e.sw.gate = gate
	seen := map[string][]bool{}
	e.sw.herdr.onCall = func(method string) { seen[method] = append(seen[method], gate.held.Load()) }
	bot := e.bot("alfa", "codex")
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"workspace.create", "agent.start"} {
		if len(seen[method]) == 0 {
			t.Fatalf("%s was never called: %v", method, seen)
		}
		for _, held := range seen[method] {
			if !held {
				t.Fatalf("%s ran without the host gate", method)
			}
		}
	}
	if len(seen["agent.wait"]) == 0 {
		t.Fatalf("the start never waited for the agent: %v", seen)
	}
	for _, held := range seen["agent.wait"] {
		if held {
			t.Fatal("the wait for the agent to be ready still held the host gate")
		}
	}
	if gate.held.Load() {
		t.Fatal("the gate was left held after the start")
	}
}

func TestASecondStartOnTheSameHostFinishesWhileTheFirstStillWaitsForItsAgent(t *testing.T) {
	e := newEnv(t, "")
	e.sw.gate = &watchedGate{}
	first, second := e.bot("alfa", "codex"), e.bot("bravo", "codex")
	parked, letGo := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.sw.herdr.onWait = func() {
		wait := false
		once.Do(func() { wait = true })
		if wait {
			close(parked)
			<-letGo
		}
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := e.svc.StartBot(context.Background(), first.ID)
		firstDone <- err
	}()
	<-parked
	secondDone := make(chan error, 1)
	go func() {
		_, err := e.svc.StartBot(context.Background(), second.ID)
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			close(letGo)
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		close(letGo)
		<-firstDone
		t.Fatal("the second start waited for the first one's agent to become ready")
	}
	if got := e.activeRun(second.ID); got.State != "running" {
		close(letGo)
		t.Fatalf("second run state = %s", got.State)
	}
	if got := e.activeRun(first.ID); got.State != "starting" {
		close(letGo)
		t.Fatalf("the first run must still be starting, got %s", got.State)
	}
	close(letGo)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if got := e.activeRun(first.ID); got.State != "running" {
		t.Fatalf("first run state = %s", got.State)
	}
}

func startWithin(t *testing.T, e *env, bot string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.StartBot(context.Background(), bot)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the start never got the host gate: an earlier start left it held")
		return nil
	}
}

func TestAStartThatFailsBeforeItsAgentIsLaunchedGivesTheHostGateBack(t *testing.T) {
	e := newEnv(t, "")
	gate := &watchedGate{}
	e.sw.gate = gate
	first, second := e.bot("alfa", "codex"), e.bot("bravo", "codex")
	e.sw.herdr.failNext["workspace.create"] = errors.New("herdr refused")
	if err := startWithin(t, e, first.ID); err == nil {
		t.Fatal("the first start must fail")
	}
	if gate.held.Load() {
		t.Fatal("a start that failed before launch left the host gate held")
	}
	if got := e.values("SELECT state FROM runs WHERE bot_id=?", first.ID); len(got) != 1 || got[0] != "exited" {
		t.Fatalf("the failed run must end exited: %v", got)
	}
	if err := startWithin(t, e, second.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.activeRun(second.ID); got.State != "running" {
		t.Fatalf("second run state = %s", got.State)
	}
}

func TestAStartWhoseAgentIsGoneDuringTheReadyWaitEndsExitedWithItsPaneClosedAndTheGateFree(t *testing.T) {
	e := newEnv(t, "")
	gate := &watchedGate{}
	e.sw.gate = gate
	first, second := e.bot("alfa", "codex"), e.bot("bravo", "codex")
	armed := false
	e.sw.herdr.onCall = func(method string) {
		if method == "agent.wait" && !armed {
			armed = true
			e.sw.herdr.failNext["agent.wait"] = errors.New("wait broke")
			e.sw.herdr.failNext["agent.get"] = errors.New("agent is gone")
		}
	}
	if err := startWithin(t, e, first.ID); err == nil {
		t.Fatal("a start whose agent vanished must fail")
	}
	if got := e.values("SELECT state FROM runs WHERE bot_id=?", first.ID); len(got) != 1 || got[0] != "exited" {
		t.Fatalf("the run must end exited: %v", got)
	}
	if len(e.sw.herdr.callsTo("pane.close")) != 1 {
		t.Fatalf("the pane of the vanished agent must be closed: %v", e.sw.herdr.methods())
	}
	if gate.held.Load() {
		t.Fatal("the host gate was left held")
	}
	if err := startWithin(t, e, second.ID); err != nil {
		t.Fatal(err)
	}
}
