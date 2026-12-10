package codexrollout

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestAppHistoryHostDefaultsAreConservative(t *testing.T) {
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','m4','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','n','codex','h','1');`)
	ctx := context.Background()
	h := AppHistoryHost{DB: store}
	if h.Enabled(ctx) || h.Source() != nil {
		t.Fatal("unwired config or source must keep history off")
	}
	if _, ok := h.CodexHome(ctx, db.Bot{ID: "b"}); ok {
		t.Fatal("no codex home without a resolver")
	}
	if p := h.CodexProgram(ctx); p != "codex" {
		t.Fatal(p)
	}
	if host, ok := h.BotHost(ctx, "b"); !ok || host != "m4" {
		t.Fatal(host, ok)
	}
	src := &fakeOnly{}
	h = AppHistoryHost{DB: store, Hook: NewHistoryHook(src), On: func(context.Context) bool { return true },
		Program: func(context.Context) (string, bool) { return "/opt/codex", true }}
	if !h.Enabled(ctx) || h.Source() != src || h.CodexProgram(ctx) != "/opt/codex" {
		t.Fatal("wired values must pass through")
	}
}

type fakeOnly struct{}

func (*fakeOnly) Supports(string) bool { return true }

func (*fakeOnly) Open(context.Context, Binding, string) (HistoryConn, error) { return nil, nil }
