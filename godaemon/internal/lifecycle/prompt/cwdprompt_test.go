package prompt

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type cwdEnv struct {
	*guardEnv
	cp  *CwdPrompt
	run db.Run
}

func newCwdEnv(t *testing.T, kind, screen string) *cwdEnv {
	t.Helper()
	e := newGuardEnv(t, kind, screen)
	cp, err := NewCwdPrompt(CwdPromptDeps{Store: e.store, Clock: &autoClock{}, Hosts: e.hosts, Runs: &fakeRuns{client: e.client}, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	pane := "pane"
	return &cwdEnv{guardEnv: e, cp: cp, run: db.Run{ID: "r", BotID: "b", State: "running", PaneID: &pane}}
}

func TestTheCwdPromptIsARetryableDialogNotComposerBusy(t *testing.T) {
	e := newGuardEnv(t, "codex", "")
	r, ok := e.g.AgentPromptDialogReason("codex", fixture(t, "codex-0.172-cwd-fork-prompt.txt"))
	if !ok || r != delivery.CodexCwdPromptReason {
		t.Fatalf("%q %v", r, ok)
	}
}

func TestAnswerIfShownPressesTwoThenRereads(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	e := newCwdEnv(t, "codex", fork)
	e.client.onEnter = func(string) string { return "• Done.\n\n› \n  gpt-5 · ~/project\n" }
	ok, err := e.cp.AnswerIfShown(context.Background(), e.run)
	if !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if len(e.client.keys) != 1 || len(e.client.keys[0]) != 1 || e.client.keys[0][0] != "2" {
		t.Fatalf("only 2＝Use current directory, never Enter／3／4: %v", e.client.keys)
	}
	if e.client.reads != 3 {
		t.Fatalf("read twice before pressing, once after: %d", e.client.reads)
	}
}

func TestAnswerIfShownLeavesOtherScreensAndKindsAlone(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	for _, c := range []struct{ kind, screen string }{{"claude", fork}, {"codex", "• Done.\n\n› \n  gpt-5 · ~/project\n"}} {
		e := newCwdEnv(t, c.kind, c.screen)
		if ok, err := e.cp.AnswerIfShown(context.Background(), e.run); ok || err != nil || len(e.client.keys) != 0 {
			t.Fatalf("%s: %v %v %v", c.kind, ok, err, e.client.keys)
		}
	}
	e := newCwdEnv(t, "codex", fork)
	e.run.PaneID = nil
	if ok, err := e.cp.AnswerIfShown(context.Background(), e.run); ok || err != nil || e.client.reads != 0 {
		t.Fatal("no pane, no read")
	}
}

func TestAnswerIfShownRefusesWhenTheScreenOrRunMoved(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	pending := func(t *testing.T, e *cwdEnv) {
		t.Helper()
		ok, err := e.cp.AnswerIfShown(context.Background(), e.run)
		if ok || !errors.Is(err, errCwdPromptPending) || len(e.client.keys) != 0 {
			t.Fatalf("%v %v %v", ok, err, e.client.keys)
		}
	}
	e := newCwdEnv(t, "codex", fork)
	e.client.truncated = true
	pending(t, e)

	e = newCwdEnv(t, "codex", fork)
	e.client.onRead = func(n int) {
		if n == 2 {
			e.client.mu.Lock()
			e.client.screen = fork + "\n"
			e.client.mu.Unlock()
		}
	}
	pending(t, e)

	e = newCwdEnv(t, "codex", fork)
	other := "other-pane"
	e.run.PaneID = &other
	e.client.screen = fork
	pending(t, e)

	e = newCwdEnv(t, "codex", fork)
	e.client.onRead = func(n int) {
		if n == 2 {
			e.hosts.bump()
		}
	}
	pending(t, e)

	e = newCwdEnv(t, "codex", fork)
	e.client.onEnter = func(s string) string { return s }
	ok, err := e.cp.AnswerIfShown(context.Background(), e.run)
	if ok || !errors.Is(err, errCwdPromptPending) || len(e.client.keys) != 1 || e.client.reads != 3 {
		t.Fatalf("a prompt still open after pressing 2 is pending: %v %v %v %d", ok, err, e.client.keys, e.client.reads)
	}
}

type splitHosts struct {
	current, runs bool
}

func (h splitHosts) IsCurrent(context.Context, ports.HostFence) bool { return h.current }
func (h splitHosts) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if !h.runs {
		return false, nil
	}
	return true, fn(ctx)
}

func TestAnswerIfShownChecksEachGuardBeforePressingTwo(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	pending := func(t *testing.T, name string, e *cwdEnv, reads int) {
		t.Helper()
		ok, err := e.cp.AnswerIfShown(context.Background(), e.run)
		if ok || !errors.Is(err, errCwdPromptPending) || len(e.client.keys) != 0 || e.client.reads != reads {
			t.Fatalf("%s: %v %v %v reads=%d", name, ok, err, e.client.keys, e.client.reads)
		}
	}
	other, styled := "other-pane", "recent"
	e := newCwdEnv(t, "codex", fork)
	e.client.readPane = &other
	pending(t, "a read answered for another pane", e, 1)

	e = newCwdEnv(t, "codex", fork)
	e.client.readSrc = &styled
	pending(t, "a read from another source", e, 1)

	withHosts := func(h Hosts) *cwdEnv {
		e := newCwdEnv(t, "codex", fork)
		cp, err := NewCwdPrompt(CwdPromptDeps{Store: e.store, Clock: &autoClock{}, Hosts: h, Runs: &fakeRuns{client: e.client}, Fast: true})
		if err != nil {
			t.Fatal(err)
		}
		e.cp = cp
		return e
	}
	pending(t, "the host fence is no longer current", withHosts(splitHosts{current: false, runs: true}), 2)
	pending(t, "the fenced send did not run", withHosts(splitHosts{current: true, runs: false}), 2)

	e = newCwdEnv(t, "codex", fork)
	e.run.ID = "r-old"
	pending(t, "the bot's active run is another run", e, 2)

	e = newCwdEnv(t, "codex", fork)
	setRunState(t, e, "stopping")
	pending(t, "a stopping run", e, 2)

	e = newCwdEnv(t, "codex", fork)
	setRunState(t, e, "starting")
	e.client.onEnter = func(string) string { return "• Done.\n\n› \n  gpt-5 · ~/project\n" }
	if ok, err := e.cp.AnswerIfShown(context.Background(), e.run); !ok || err != nil || len(e.client.keys) != 1 {
		t.Fatalf("the prompt mostly shows while the run is starting: %v %v %v", ok, err, e.client.keys)
	}
}

func setRunState(t *testing.T, e *cwdEnv, state string) {
	t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE runs SET state = ? WHERE id = 'r'", state)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnswerIfShownSettlesBeforeRereading(t *testing.T) {
	e := newCwdEnv(t, "codex", fixture(t, "codex-0.172-cwd-fork-prompt.txt"))
	clock := &autoClock{}
	cp, err := NewCwdPrompt(CwdPromptDeps{Store: e.store, Clock: clock, Hosts: e.hosts, Runs: &fakeRuns{client: e.client}})
	if err != nil {
		t.Fatal(err)
	}
	e.client.onEnter = func(string) string { return "• Done.\n\n› \n  gpt-5 · ~/project\n" }
	if ok, err := cp.AnswerIfShown(context.Background(), e.run); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if got := time.Duration(clock.now); got != 600*time.Millisecond {
		t.Fatalf("the menu needs SETTLE to close after pressing 2 before the screen is read again: slept %v", got)
	}
}
