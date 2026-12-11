package codexrollout

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type historyEnv struct {
	enabled bool
	host    string
	hostErr error
	home    string
	tool    string
	asked   []string
}

func (e *historyEnv) CodexHistoryEnabled(context.Context) bool { return e.enabled }
func (e *historyEnv) BotHost(context.Context, string) (string, error) {
	return e.host, e.hostErr
}
func (e *historyEnv) CodexHome(context.Context, db.Bot) (string, bool) { return e.home, e.home != "" }
func (e *historyEnv) CachedToolPath(_ context.Context, host, tool string) (string, bool) {
	e.asked = append(e.asked, host+"/"+tool)
	return e.tool, e.tool != ""
}

func TestTheHistoryHostAdaptsTheDaemonServices(t *testing.T) {
	ctx := context.Background()
	env := &historyEnv{enabled: true, host: "local", home: "/h/.codex"}
	stub := &StubSource{}
	h := NewHistoryHost(env, NewHistoryHook(stub))
	if !h.Enabled(ctx) || h.Source() != HistorySource(stub) {
		t.Fatal("enabled and the hook's source")
	}
	if host, ok := h.BotHost(ctx, "b"); !ok || host != "local" {
		t.Fatal(host)
	}
	if home, ok := h.CodexHome(ctx, db.Bot{ID: "b"}); !ok || home != "/h/.codex" {
		t.Fatal(home)
	}
	if p := h.CodexProgram(ctx); p != "codex" || env.asked[0] != "local/codex" {
		t.Fatalf("no cached path falls back to codex: %q %v", p, env.asked)
	}
	env.tool = "/opt/bin/codex"
	if p := h.CodexProgram(ctx); p != "/opt/bin/codex" {
		t.Fatal(p)
	}
	env.hostErr = errors.New("db")
	if _, ok := h.BotHost(ctx, "b"); ok {
		t.Fatal("a failed host lookup is none")
	}
	env.enabled = false
	if h.Enabled(ctx) || NewHistoryHost(env, nil).Source() != nil {
		t.Fatal("disabled; no hook, no source")
	}
}
