package runtimepolicy

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func settings(t *testing.T, raw string) *RuntimeSettings {
	t.Helper()
	s, err := Parse(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return &s
}

func u32(v uint32) *uint32 { return &v }
func i64(v int64) *int64   { return &v }
func boolp(v bool) *bool   { return &v }

func TestBotOverrideThenRolePolicyResolveInOrder(t *testing.T) {
	role := settings(t, `{"context_tokens": 200000, "keep_warm": true, "keep_warm_after_min": 30}`)
	ov := settings(t, `{"context_tokens": 512000, "keep_warm_after_min": 40}`)

	if none := Merge(nil, nil); !reflect.DeepEqual(none, Effective{}) {
		t.Fatalf("no layer must give the empty result: %#v", none)
	}
	r := Merge(nil, role)
	if !reflect.DeepEqual(r.ContextTokens, u32(200000)) || !reflect.DeepEqual(r.KeepWarm, boolp(true)) || !reflect.DeepEqual(r.KeepWarmAfterMin, i64(30)) {
		t.Fatalf("role only: %#v", r)
	}
	o := Merge(ov, role)
	if !reflect.DeepEqual(o.ContextTokens, u32(512000)) || !reflect.DeepEqual(o.KeepWarm, boolp(true)) || !reflect.DeepEqual(o.KeepWarmAfterMin, i64(40)) {
		t.Fatalf("override over role: %#v", o)
	}
	partial := settings(t, `{"keep_warm": false}`)
	if !reflect.DeepEqual(Merge(partial, role).KeepWarm, boolp(false)) {
		t.Fatal("an override that sets keep_warm=false must win over the role")
	}
}

func TestKindDefaultContextAppliesOnlyWhenNoLayerSetsIt(t *testing.T) {
	role := settings(t, `{"context_tokens": 300000}`)
	ov := settings(t, `{"context_tokens": 500000}`)
	def := u32(400_000)
	cases := []struct {
		name string
		got  *uint32
		want *uint32
	}{
		{"agy default", ForKind("agy", nil, nil).ContextTokens, def},
		{"agy role beats default", ForKind("agy", nil, role).ContextTokens, u32(300_000)},
		{"agy override beats role", ForKind("agy", ov, role).ContextTokens, u32(500_000)},
		{"claude default #2324", ForKind("claude", nil, nil).ContextTokens, def},
		{"codex has no default", ForKind("codex", nil, nil).ContextTokens, nil},
		{"share bot claude default", ForBot("claude", true, nil, nil).ContextTokens, def},
		{"share bot role beats default", ForBot("claude", true, nil, role).ContextTokens, u32(300_000)},
		{"share bot override beats role", ForBot("claude", true, ov, role).ContextTokens, u32(500_000)},
		{"non-share claude default", ForBot("claude", false, nil, nil).ContextTokens, def},
		{"share codex gets the default", ForBot("codex", true, nil, nil).ContextTokens, def},
	}
	for _, c := range cases {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Fatalf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestUnknownFieldsAreRefused(t *testing.T) {
	if _, err := Parse(`{"keep_warm": true, "bogus": 1}`); err == nil {
		t.Fatal("an unknown field must be refused")
	}
}

func TestTuningUsesEffectiveValuesAndFallsBackWhenInconsistent(t *testing.T) {
	const def = 58 * 60
	none := Effective{}
	if got := none.KeepWarmTuning(def); got.Enabled != nil || got.KeepWarmAfterSecs != def || got.CompactAfterSecs != nil || got.MinContextPct != nil {
		t.Fatalf("no settings must give the defaults, got %+v", got)
	}

	e := Merge(nil, settings(t, `{"keep_warm_after_min": 30, "hot_compact_after_min": 50, "hot_compact_min_pct": 60}`))
	got := e.KeepWarmTuning(def)
	if got.KeepWarmAfterSecs != 30*60 || got.CompactAfterSecs == nil || *got.CompactAfterSecs != 50*60 || got.MinContextPct == nil || *got.MinContextPct != 60.0 {
		t.Fatalf("effective values not used: %+v", got)
	}

	bad := Merge(nil, settings(t, `{"keep_warm_after_min": 30, "hot_compact_after_min": 20}`))
	if got := bad.KeepWarmTuning(def); got.CompactAfterSecs != nil {
		t.Fatalf("hot compact at or below keep-warm must fall back to default, got %+v", got)
	}

	for _, m := range []int64{4, 60} {
		out := Merge(nil, settings(t, fmt.Sprintf(`{"keep_warm_after_min": %d}`, m)))
		if got := out.KeepWarmTuning(def); got.KeepWarmAfterSecs != def {
			t.Fatalf("keep_warm_after_min %d is outside 5..=59 and must fall back, got %d", m, got.KeepWarmAfterSecs)
		}
	}
}

func TestKeyNamesMustMatchExactlyAndNotRepeat(t *testing.T) {
	for _, raw := range []string{
		`{"KEEP_WARM":true}`,
		`{"Context_Tokens":1}`,
		`{"keep_warm":true,"keep_warm":false}`,
		`{"keep_warm":true,"KEEP_WARM":true}`,
		`{"keep_warm":{"x":1}}`,
	} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("%s must be refused like Rust deny_unknown_fields, not accepted", raw)
		}
		if p := parseOptional(&raw); p != nil {
			t.Fatalf("%s must count as unset", raw)
		}
	}
	ok := settings(t, `{"keep_warm":true,"context_tokens":1}`)
	if ok.KeepWarm == nil || !*ok.KeepWarm || ok.ContextTokens == nil || *ok.ContextTokens != 1 {
		t.Fatalf("exact keys must still parse: %+v", ok)
	}
}

func TestBrokenOrNonObjectJSONIsTreatedAsUnset(t *testing.T) {
	for _, raw := range []string{"", "{", "null", "[]", `{"keep_warm": true} x`, `{"context_tokens": 1.5}`, `{"context_tokens": -1}`} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("%q must not parse", raw)
		}
		if p := parseOptional(&raw); p != nil {
			t.Fatalf("%q as an override must count as unset", raw)
		}
	}
	if p := parseOptional(nil); p != nil {
		t.Fatal("no override must stay nil")
	}
}

func freshDB(t *testing.T) *sql.DB {
	t.Helper()
	fresh, err := os.ReadFile("../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "fresh.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(string(fresh)); err != nil {
		t.Fatalf("load fresh.sql: %v", err)
	}
	return conn
}

func TestEffectiveRuntimeReadsTheThreeLayersFromTheDatabase(t *testing.T) {
	conn := freshDB(t)
	ctx := context.Background()
	roles := `{"executor": {"context_tokens": 200000, "keep_warm": true, "keep_warm_after_min": 30}, "broken": {"nope": 1}}`
	if err := db.Insert(ctx, conn, &db.Project{ID: "p1", Path: "/x", Label: "x", Host: "local", CreatedAt: "t0", Mode: "parent_child", ExecutorPoolJSON: "{}", RolePolicyJSON: roles, ExecutorGrantsJSON: "[]", SpecialistDispatch: 1}); err != nil {
		t.Fatal(err)
	}
	mk := func(id, kind string, role, override *string) *db.Bot {
		b := db.NewBot(id, "p1", id, kind, "h-"+id, "t0")
		b.Role = role
		b.RuntimeOverrideJSON = override
		if err := db.Insert(ctx, conn, &b); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	executor := strPtr("executor")
	broken := strPtr("broken")
	missing := strPtr("ghost")
	plain := mk("plain", "claude", nil, nil)
	withRole := mk("withrole", "claude", executor, nil)
	withOverride := mk("withov", "claude", executor, strPtr(`{"context_tokens": 512000, "keep_warm": false}`))
	badOverride := mk("badov", "claude", executor, strPtr(`{"unknown_key": 1}`))
	brokenRole := mk("brokenrole", "codex", broken, nil)
	ghostRole := mk("ghost", "codex", missing, nil)
	if _, err := conn.ExecContext(ctx, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('plain','trusted','/ws','t0')"); err != nil {
		t.Fatal(err)
	}

	check := func(name string, bot *db.Bot, want Effective) {
		t.Helper()
		got, err := EffectiveRuntime(ctx, conn, bot)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %#v, want %#v", name, got, want)
		}
	}
	check("a trusted share bot with no role or override gets the default", plain, Effective{ContextTokens: u32(400_000)})
	check("role layer applies", withRole, Effective{ContextTokens: u32(200_000), KeepWarm: boolp(true), KeepWarmAfterMin: i64(30)})
	check("bot override wins over the role", withOverride, Effective{ContextTokens: u32(512_000), KeepWarm: boolp(false), KeepWarmAfterMin: i64(30)})
	check("an unreadable override is ignored and the role still applies", badOverride, Effective{ContextTokens: u32(200_000), KeepWarm: boolp(true), KeepWarmAfterMin: i64(30)})
	check("an unreadable role entry counts as unset", brokenRole, Effective{})
	check("a role name the project does not have counts as unset", ghostRole, Effective{})
}

func strPtr(s string) *string { return &s }
