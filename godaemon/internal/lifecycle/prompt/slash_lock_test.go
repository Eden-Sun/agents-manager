package prompt

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lockProbe struct {
	*slashFakes
	locks *appstate.BotLocks
	seen  []string
}

func (p *lockProbe) check(stage string) {
	if g, ok := p.locks.TryLockBot("b"); ok {
		g.Unlock()
		p.seen = append(p.seen, stage+":unlocked")
		return
	}
	p.seen = append(p.seen, stage+":held")
}

func (p *lockProbe) RetryOnce(context.Context, ports.RunID) error {
	p.check("retry")
	return nil
}

func (p *lockProbe) Apply(context.Context, Client, string, live.Settings, *bool, []string, string, string) (live.CodexRuntime, error) {
	p.check("apply")
	return live.CodexRuntime{}, nil
}

func (p *lockProbe) PersistAndCommit(ctx context.Context, d RuntimeDebt) (string, bool) {
	p.check("commit")
	return p.slashFakes.PersistAndCommit(ctx, d)
}

func TestARevisionedLiveApplyHoldsTheBotsOwnLockThroughApplyAndBookkeeping(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "codex", "")
	locks := appstate.NewBotLocks()
	p := &lockProbe{slashFakes: e.f, locks: locks}
	s, err := NewSlash(SlashDeps{Store: e.store, Locks: locks, Clock: e.clock, Runs: e.runs, Targets: e.f, Memo: e.f, Messages: e.f,
		Codex: p, Debt: p, Status: e.f, Interrupt: e.f, Maintenance: e.f, Agy: e.f, API: e.f, Progress: e.f, Windows: NewLiveApplyWindows(e.clock), Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	out := s.ApplyLiveSettingWithRevision(testCtx, "b", []string{"model"}, "base", "rev")
	if out.Kind != LiveApplied {
		t.Fatalf("the apply must go through: %+v", out)
	}
	want := []string{"retry:held", "apply:held", "commit:held"}
	if len(p.seen) != len(want) {
		t.Fatalf("stages %v, want %v", p.seen, want)
	}
	for i := range want {
		if p.seen[i] != want[i] {
			t.Fatalf("stages %v, want %v", p.seen, want)
		}
	}
	if g, ok := locks.TryLockBot("b"); !ok {
		t.Fatal("the lock is released once the apply returns")
	} else {
		g.Unlock()
	}
}
