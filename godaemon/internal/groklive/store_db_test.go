package groklive

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const dbSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid','p','kid','grok','h1','t','child','grok-4','high');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('usr','p','usr','grok','h2','t','user','grok-4','high');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','kid','running','idle','w1:p1','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, ended_at) VALUES ('old','usr','exited','idle','w1:p2','test','t','t');`

func newDBStore(t *testing.T) (Store, *[]string) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, dbSeed)
	var changed []string
	return Store{DB: store, Emit: func(_ context.Context, kind string, payload map[string]any) {
		if kind == "bot_changed" {
			changed = append(changed, payload["bot_id"].(string))
		}
	}}, &changed
}

func mustBot(t *testing.T, s Store, id string) db.Bot {
	t.Helper()
	b, err := s.Bot(context.Background(), id)
	if err != nil || b == nil {
		t.Fatalf("bot %s: %v", id, err)
	}
	return *b
}

func TestStoreFollowChildWritesOnlyChildrenAndEmitsOnlyWhenSomethingChanged(t *testing.T) {
	s, changed := newDBStore(t)
	ctx := context.Background()
	if err := s.FollowChild(ctx, "kid", p("grok-4-fast"), nil); err != nil {
		t.Fatal(err)
	}
	if b := mustBot(t, s, "kid"); *b.Model != "grok-4-fast" || *b.Effort != "high" {
		t.Fatalf("model 跟著改、effort 留著：%v %v", *b.Model, *b.Effort)
	}
	if err := s.FollowChild(ctx, "kid", p("grok-4-fast"), p("high")); err != nil {
		t.Fatal(err)
	}
	if err := s.FollowChild(ctx, "usr", p("grok-4-fast"), p("low")); err != nil {
		t.Fatal(err)
	}
	if err := s.FollowChild(ctx, "kid", nil, nil); err != nil {
		t.Fatal(err)
	}
	if b := mustBot(t, s, "usr"); *b.Model != "grok-4" || *b.Effort != "high" {
		t.Fatal("使用者 bot 的設定不動")
	}
	if len(*changed) != 1 || (*changed)[0] != "kid" {
		t.Fatalf("真的改到 child 才推 bot_changed：%v", *changed)
	}
}

func TestStoreWriteRuntimeKeepsColumnsLeftNil(t *testing.T) {
	s, _ := newDBStore(t)
	ctx := context.Background()
	if err := s.WriteRuntime(ctx, "r", p("grok-4"), p("high")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteRuntime(ctx, "r", nil, p("low")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteRuntime(ctx, "r", p("grok-4-fast"), nil); err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, "r")
	if err != nil || r == nil || *r.RuntimeModel != "grok-4-fast" || *r.RuntimeEffort != "low" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestStoreActiveRunIDIsTheLiveRunOnly(t *testing.T) {
	s, _ := newDBStore(t)
	ctx := context.Background()
	if id, ok := s.ActiveRunID(ctx, "kid"); !ok || id != "r" {
		t.Fatalf("活的 run：%q %v", id, ok)
	}
	if id, ok := s.ActiveRunID(ctx, "usr"); ok {
		t.Fatalf("結束的 run 不算：%q", id)
	}
}

func TestStoreWriteErrorsSurface(t *testing.T) {
	s, _ := newDBStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.WriteRuntime(ctx, "r", p("x"), nil) == nil || s.FollowChild(ctx, "kid", p("x"), nil) == nil {
		t.Fatal("寫失敗要回錯，下一輪才重試")
	}
	if _, ok := s.ActiveRunID(ctx, "kid"); ok {
		t.Fatal("讀失敗不算有活的 run")
	}
}

type herdrFake struct {
	ports.HerdrPort
	text string
	err  error
}

func (h herdrFake) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, _ string, _ ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if h.err != nil {
		return ports.HerdrPaneRead{}, h.err
	}
	return ports.HerdrPaneRead{Text: h.text}, nil
}

func TestReadVisibleIsUnknownWhenThePaneIsMissingOrTheReadFails(t *testing.T) {
	ctx := context.Background()
	s, _ := newDBStore(t)
	pane := func(ok bool) func(context.Context, db.Run) (Pane, bool) {
		return func(context.Context, db.Run) (Pane, bool) { return Pane{}, ok }
	}
	if txt, ok := (Store{DB: s.DB, Herdr: herdrFake{text: "x"}, PaneFor: pane(true)}).ReadVisible(ctx, "r", "w1:p1", 60); !ok || txt != "x" {
		t.Fatal("讀得到就回畫面")
	}
	if _, ok := (Store{DB: s.DB, Herdr: herdrFake{err: errors.New("gone")}, PaneFor: pane(true)}).ReadVisible(ctx, "r", "w1:p1", 60); ok {
		t.Fatal("讀失敗不算讀到")
	}
	if _, ok := (Store{DB: s.DB, Herdr: herdrFake{text: "x"}, PaneFor: pane(false)}).ReadVisible(ctx, "r", "w1:p1", 60); ok {
		t.Fatal("找不到 pane 不算讀到")
	}
}
