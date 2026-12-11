package groklive

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const scopeSeed = twoSessionSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid2','p','kid2','grok','h3','t','child','grok-4.6','high');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, ended_at, runtime_model, runtime_effort) VALUES ('rk-old','kid','exited','idle','w1:p1','sC','t','t','old-m','old-e');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, runtime_effort) VALUES ('r2','kid2','running','idle','w1:p2','sA','t','grok-4.6','high');`

type probed struct {
	Store
	locks   *appstate.BotLocks
	blocked map[string]bool
}

func (g *probed) probe(step, botID string) {
	if lk, ok := g.locks.TryLockBot(ports.BotID(botID)); ok {
		lk.Unlock()
		g.blocked[step] = false
		return
	}
	g.blocked[step] = true
}

func (g *probed) ReadVisible(ctx context.Context, runID, paneID string, lines uint32) (string, bool) {
	g.probe("read", "kid")
	return g.Store.ReadVisible(ctx, runID, paneID, lines)
}
func (g *probed) FollowChild(ctx context.Context, botID string, m, e *string) error {
	g.probe("bot", botID)
	return g.Store.FollowChild(ctx, botID, m, e)
}
func (g *probed) WriteRuntime(ctx context.Context, runID string, m, e *string) error {
	g.probe("runtime", "kid")
	return g.Store.WriteRuntime(ctx, runID, m, e)
}

func TestSyncRuntimeBlocksAnotherWriterOfTheBotAndTouchesOnlyItsOwnRows(t *testing.T) {
	store, _ := testdb.ShadowStore(t, scopeSeed)
	locks := appstate.NewBotLocks()
	f := &sessFx{lock: &lockFake{}}
	f.herdr = &sessionHerdr{lock: f.lock, screens: map[string]string{"sA": footer("Grok 4.7 (low)")}}
	f.st = Store{DB: store, Locks: locks, Herdr: f.herdr,
		PaneFor:  newSessFx(t).st.PaneFor,
		Emit:     func(context.Context, string, map[string]any) {},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}
	g := &probed{Store: f.st, locks: locks, blocked: map[string]bool{}}
	ctx := context.Background()
	SyncRuntime(ctx, g, "kid", "rk", "w1:p1", nil)
	for _, step := range []string{"read", "bot", "runtime"} {
		if blocked, seen := g.blocked[step]; !seen || !blocked {
			t.Fatalf("%s 時同一顆 bot 的另一個寫入者要被擋住：%v", step, g.blocked)
		}
	}
	if lk, ok := locks.TryLockBot("kid"); !ok {
		t.Fatal("結束後要放鎖")
	} else {
		lk.Unlock()
	}
	if got := f.runtime(t, "rk"); got != "grok-4.7/low" {
		t.Fatalf("寫到目標 run：%s", got)
	}
	for id, want := range map[string]string{"rk-old": "old-m/old-e", "r2": "grok-4.6/high", "ru": "grok-4.6/high"} {
		if got := f.runtime(t, id); got != want {
			t.Fatalf("%s 不動：%s", id, got)
		}
	}
	b, err := f.st.Bot(ctx, "kid2")
	if err != nil || b == nil || s(b.Model) != "grok-4.6" || s(b.Effort) != "high" {
		t.Fatalf("別顆 child 的設定不動：%+v %v", b, err)
	}
}
