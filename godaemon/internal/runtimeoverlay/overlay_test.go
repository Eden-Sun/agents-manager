package runtimeoverlay

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

func str(s string) *string { return &s }

func u32(v uint32) *uint32 { return &v }

func tokens(eff runtimepolicy.Effective) uint32 {
	if eff.ContextTokens == nil {
		return 0
	}
	return *eff.ContextTokens
}

func TestResolvePicksTheSourceOfTheContextWindow(t *testing.T) {
	roles := map[string]any{
		"dev":    map[string]any{"context_tokens": 600_000, "keep_warm": true},
		"broken": map[string]any{"context_tokens": 600_000, "bogus": 1},
	}
	cases := []struct {
		name   string
		bot    db.Bot
		share  bool
		tokens uint32
		apply  Apply
	}{
		{"claude without policy gets the claude default", db.Bot{Kind: "claude"}, false, 400_000, ClaudeDefault},
		{"muse-claude is a claude harness", db.Bot{Kind: "muse-claude"}, false, 400_000, ClaudeDefault},
		{"codex without policy is left alone", db.Bot{Kind: "codex"}, false, 0, Off},
		{"agy without policy is left alone", db.Bot{Kind: "agy"}, false, 0, Off},
		{"a share bot always applies", db.Bot{Kind: "codex"}, true, 400_000, Explicit},
		{"the role policy applies", db.Bot{Kind: "codex", Role: str("dev")}, false, 600_000, Explicit},
		{"an unknown role is ignored", db.Bot{Kind: "codex", Role: str("ops")}, false, 0, Off},
		{"a role with an unknown field is ignored", db.Bot{Kind: "claude", Role: str("broken")}, false, 400_000, ClaudeDefault},
		{"the bot override wins over the role", db.Bot{Kind: "codex", Role: str("dev"), RuntimeOverrideJSON: str(`{"context_tokens":300000}`)}, false, 300_000, Explicit},
		{"an unreadable override falls back to the role", db.Bot{Kind: "codex", Role: str("dev"), RuntimeOverrideJSON: str(`[1]`)}, false, 600_000, Explicit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eff, apply := Resolve(c.bot, roles, c.share)
			if tokens(eff) != c.tokens || apply != c.apply {
				t.Fatalf("Resolve = %d, %v; want %d, %v", tokens(eff), apply, c.tokens, c.apply)
			}
		})
	}
	eff, _ := Resolve(db.Bot{Kind: "codex", Role: str("dev"), RuntimeOverrideJSON: str(`{"context_tokens":300000}`)}, roles, false)
	if eff.KeepWarm == nil || !*eff.KeepWarm {
		t.Fatal("fields the override leaves unset must still come from the role")
	}
}

func TestBuildTurnsTheWindowIntoLaunchParameters(t *testing.T) {
	cases := []struct {
		name  string
		bot   db.Bot
		ctx   *uint32
		apply Apply
		model *string
		env   map[string]string
		args  []string
	}{
		{"off sets nothing", db.Bot{Kind: "claude", Model: str("opus")}, u32(400_000), Off, nil, nil, nil},
		{"no window sets nothing", db.Bot{Kind: "claude", Model: str("opus")}, nil, Explicit, nil, nil, nil},
		{"the claude default only sets the compact window", db.Bot{Kind: "claude", Model: str("opus")}, u32(400_000), ClaudeDefault, nil, map[string]string{autoCompactEnv: "400000"}, nil},
		{"claude above the base window gets the long-context model", db.Bot{Kind: "claude", Model: str("opus")}, u32(500_000), Explicit, str("opus[1m]"), map[string]string{autoCompactEnv: "500000"}, nil},
		{"the long-context suffix is not doubled", db.Bot{Kind: "claude", Model: str("opus[1m]")}, u32(500_000), Explicit, nil, map[string]string{autoCompactEnv: "500000"}, nil},
		{"claude at the base window keeps its model", db.Bot{Kind: "claude", Model: str("opus")}, u32(200_000), Explicit, nil, map[string]string{autoCompactEnv: "200000"}, nil},
		{"claude above the base window without a model is not applied", db.Bot{Kind: "claude"}, u32(500_000), Explicit, nil, nil, nil},
		{"below the minimum is not applied", db.Bot{Kind: "codex"}, u32(100_000), Explicit, nil, nil, nil},
		{"a kind without a known window is not applied", db.Bot{Kind: "grok", Model: str("g")}, u32(400_000), Explicit, nil, nil, nil},
		{"codex is clamped to its window", db.Bot{Kind: "codex", Model: str("gpt")}, u32(1_000_000), Explicit, nil, nil, []string{"-c", "model_auto_compact_token_limit=400000"}},
		{"agy gets the auto-compact override", db.Bot{Kind: "agy", Model: str("gemini-x")}, u32(400_000), Explicit, nil, map[string]string{agyAutoCompactEnv: "400000"}, nil},
		{"agy is clamped to its window", db.Bot{Kind: "agy"}, u32(2_000_000), Explicit, nil, map[string]string{agyAutoCompactEnv: "1048576"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eff := runtimepolicy.Effective{ContextTokens: c.ctx}
			o := Build(c.bot, eff, c.apply)
			if (o.Model == nil) != (c.model == nil) || o.Model != nil && *o.Model != *c.model {
				t.Fatalf("model = %v; want %v", deref(o.Model), deref(c.model))
			}
			if len(o.Env) != len(c.env) {
				t.Fatalf("env = %v; want %v", o.Env, c.env)
			}
			for k, v := range c.env {
				if o.Env[k] != v {
					t.Fatalf("env = %v; want %v", o.Env, c.env)
				}
			}
			if len(o.Args) != len(c.args) {
				t.Fatalf("args = %v; want %v", o.Args, c.args)
			}
			for i := range c.args {
				if o.Args[i] != c.args[i] {
					t.Fatalf("args = %v; want %v", o.Args, c.args)
				}
			}
			if o.Eff.ContextTokens != c.ctx {
				t.Fatal("Build must carry the effective policy through")
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestPolicyRevChangesWithEveryAppliedField(t *testing.T) {
	base := runtimepolicy.Effective{ContextTokens: u32(400_000)}
	a, err := PolicyRevOf(base, turbo.Decision{})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := PolicyRevOf(runtimepolicy.Effective{ContextTokens: u32(400_000)}, turbo.Decision{}); again != a || len(a) != 16 {
		t.Fatalf("rev not stable: %q vs %q", a, again)
	}
	yes := true
	mins := int64(10)
	for name, eff := range map[string]runtimepolicy.Effective{
		"context":    {ContextTokens: u32(500_000)},
		"keep warm":  {ContextTokens: u32(400_000), KeepWarm: &yes},
		"warm after": {ContextTokens: u32(400_000), KeepWarmAfterMin: &mins},
		"hot after":  {ContextTokens: u32(400_000), HotCompactAfterMin: &mins},
		"hot pct":    {ContextTokens: u32(400_000), HotCompactMinPct: &mins},
		"web search": {ContextTokens: u32(400_000), WebSearch: &yes},
		"web fetch":  {ContextTokens: u32(400_000), WebFetch: &yes},
	} {
		b, err := PolicyRevOf(eff, turbo.Decision{})
		if err != nil || b == a {
			t.Fatalf("%s: rev %q unchanged (%v)", name, b, err)
		}
	}
	now, err := PolicyRevNow(db.Bot{Kind: "claude"}, nil, false, turbo.Decision{})
	if err != nil || now != a {
		t.Fatalf("PolicyRevNow for a default claude = %q; want %q", now, a)
	}
}

func TestForReadsTheProjectRolePolicyAndShareState(t *testing.T) {
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at, role_policy_json) VALUES ('p','/p','p','local','t','{"dev":{"context_tokens":600000}}');
INSERT INTO projects (id, path, label, host, created_at, role_policy_json) VALUES ('bad','/b','b','local','t','not json');
INSERT INTO bots (id, project_id, name, kind, model, role, hook_token, created_at) VALUES ('dev','p','dev','codex','gpt','dev','t1','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('shared','p','shared','codex','gpt','t2','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('shared','trusted','/w','t');
INSERT INTO bots (id, project_id, name, kind, model, role, hook_token, created_at) VALUES ('odd','bad','odd','codex','gpt','dev','t3','t');
`)
	ctx := context.Background()
	get := func(id string) Overlay {
		t.Helper()
		var o Overlay
		err := store.Read(func(q db.CoreConn) error {
			bot, err := db.Fetch[db.Bot](ctx, q, id)
			if err != nil || bot == nil {
				t.Fatalf("bot %s: %v", id, err)
			}
			o, err = For(ctx, q, *bot)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if o := get("dev"); tokens(o.Eff) != 600_000 || len(o.Args) != 2 || o.Args[1] != "model_auto_compact_token_limit=400000" {
		t.Fatalf("role policy not applied: %+v", o)
	}
	if o := get("shared"); tokens(o.Eff) != 400_000 || len(o.Args) != 2 {
		t.Fatalf("share bot default not applied: %+v", o)
	}
	if o := get("odd"); o.Eff.ContextTokens != nil || o.Args != nil {
		t.Fatalf("an unreadable project policy must apply nothing: %+v", o)
	}
}
