package claudelive

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const dbSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid','p','kid','claude','h1','t','child','claude-opus-5-5','high');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('usr','p','usr','claude','h2','t','user','claude-opus-5-5','high');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','kid','running','idle','w1:p1','test','t');`

type dbFx struct {
	s       Store
	changed []string
}

func newDBFx(t *testing.T) *dbFx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, dbSeed)
	f := &dbFx{}
	f.s = Store{DB: store, Emit: func(_ context.Context, kind string, payload map[string]any) {
		if kind == "bot_changed" {
			f.changed = append(f.changed, payload["bot_id"].(string))
		}
	}}
	return f
}

func (f *dbFx) bot(t *testing.T, id string) db.Bot {
	t.Helper()
	b, err := f.s.Bot(context.Background(), id)
	if err != nil || b == nil {
		t.Fatalf("bot %s: %v", id, err)
	}
	return *b
}

func (f *dbFx) run(t *testing.T, id string) db.Run {
	t.Helper()
	r, err := f.s.Run(context.Background(), id)
	if err != nil || r == nil {
		t.Fatalf("run %s: %v", id, err)
	}
	return *r
}

func TestStoreWriteRuntimeKeepsColumnsLeftNil(t *testing.T) {
	f, ctx := newDBFx(t), context.Background()
	if err := f.s.WriteRuntime(ctx, "r", p("claude-sonnet-5-5"), p("high")); err != nil {
		t.Fatal(err)
	}
	if err := f.s.WriteRuntime(ctx, "r", nil, p("max")); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, "r")
	eq(t, r.RuntimeModel, p("claude-sonnet-5-5"), "nil 的 model 保留原值")
	eq(t, r.RuntimeEffort, p("max"), "effort 寫入")
}

func TestStoreWriteBotKeepsColumnsLeftNil(t *testing.T) {
	f, ctx := newDBFx(t), context.Background()
	if err := f.s.WriteBot(ctx, "kid", p("claude-haiku-4-5"), nil); err != nil {
		t.Fatal(err)
	}
	b := f.bot(t, "kid")
	eq(t, b.Model, p("claude-haiku-4-5"), "model 寫入")
	eq(t, b.Effort, p("high"), "nil 的 effort 保留原值")
}

func TestStoreClearChildEffortEmitsOnlyWhenItChangedAChild(t *testing.T) {
	f, ctx := newDBFx(t), context.Background()
	if err := f.s.ClearChildEffort(ctx, "kid"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.bot(t, "kid").Effort, nil, "child 的 effort 清成 NULL")
	eq(t, f.bot(t, "kid").Model, p("claude-opus-5-5"), "model 不動")
	if len(f.changed) != 1 || f.changed[0] != "kid" {
		t.Fatalf("第一次清除要發一次 bot_changed：%v", f.changed)
	}
	if err := f.s.ClearChildEffort(ctx, "kid"); err != nil {
		t.Fatal(err)
	}
	if len(f.changed) != 1 {
		t.Fatalf("已是 NULL 再清不發：%v", f.changed)
	}
	if err := f.s.ClearChildEffort(ctx, "usr"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.bot(t, "usr").Effort, p("high"), "非 child 不動")
	if len(f.changed) != 1 {
		t.Fatalf("非 child 不發：%v", f.changed)
	}
}

func TestStoreWriteErrorsSurface(t *testing.T) {
	f := newDBFx(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.s.WriteRuntime(ctx, "r", p("x"), nil); err == nil {
		t.Fatal("寫入失敗要回錯，讓 Observe 下一輪重試")
	}
	eq(t, f.run(t, "r").RuntimeModel, nil, "失敗時沒寫入")
}
