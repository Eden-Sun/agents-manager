package agylive

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const lockScopeSeed = samePaneSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES ('kid2','p','kid2','agy','h3','t','child','gemini-3.8-flash-low');`

type probed struct {
	Store
	locks   *appstate.BotLocks
	blocked map[string]bool
}

func (g *probed) probe(step string) {
	if lk, ok := g.locks.TryLockBot("kid"); ok {
		lk.Unlock()
		g.blocked[step] = false
		return
	}
	g.blocked[step] = true
}

func (g *probed) Read(ctx context.Context, runID, paneID, source string, lines uint32) (string, bool) {
	g.probe("read-" + source)
	return g.Store.Read(ctx, runID, paneID, source, lines)
}
func (g *probed) ActiveRunID(ctx context.Context, botID string) (string, bool) {
	g.probe("active")
	return g.Store.ActiveRunID(ctx, botID)
}
func (g *probed) FollowChildModel(ctx context.Context, botID, model string) error {
	g.probe("bot")
	return g.Store.FollowChildModel(ctx, botID, model)
}
func (g *probed) WriteRuntimeModel(ctx context.Context, runID, model string) error {
	g.probe("runtime")
	return g.Store.WriteRuntimeModel(ctx, runID, model)
}

func TestBothPathsBlockAnotherWriterOfTheBotAndTouchOnlyTheirOwnRows(t *testing.T) {
	for name, hint := range map[string]string{"recent": "沒有框底\n", "visible": screen("  ? for shortcuts      Gemini 3.8 Flash · low")} {
		t.Run(name, func(t *testing.T) {
			f := newSamePane(t)
			store, _ := testdb.ShadowStore(t, lockScopeSeed)
			locks := appstate.NewBotLocks()
			f.d.Store.DB, f.d.Store.Locks = store, locks
			g := &probed{Store: f.d.Store, locks: locks, blocked: map[string]bool{}}
			ctx := context.Background()
			f.live.SyncRuntime(ctx, g, "kid", "rk", "w1:p1", hint)
			want := map[string]bool{"active": true, "bot": true, "runtime": true, "read-" + name: name == "visible"}
			for step, blocked := range want {
				if got, seen := g.blocked[step]; !seen || got != blocked {
					t.Fatalf("%s 擋住 = %v，要 %v：%v", step, got, blocked, g.blocked)
				}
			}
			if lk, ok := locks.TryLockBot("kid"); !ok {
				t.Fatal("結束後要放鎖")
			} else {
				lk.Unlock()
			}
			if got := f.cols(t, "rk"); got[:21] != "gemini-3.8-flash-high" {
				t.Fatalf("寫到目標 run：%s", got)
			}
			f.neighboursUntouched(t)
			b, err := g.Store.Bot(ctx, "kid2")
			if err != nil || b == nil || s(b.Model) != "gemini-3.8-flash-low" {
				t.Fatalf("別顆 child 的設定不動：%+v %v", b, err)
			}
		})
	}
}
