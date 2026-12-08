package runaux

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func strPtrOf(s string) *string { return &s }

func lastKnownBody(kind, host, source, fetchedAt string, models ...string) map[string]any {
	list := []any{}
	for _, id := range models {
		list = append(list, map[string]any{"id": id})
	}
	return map[string]any{"kind": kind, "host": host, "source": source, "fetched_at": fetchedAt, "models": list}
}

func TestSafePartKeepsPlainNamesAndHashesTheRest(t *testing.T) {
	if got := safePart("codex"); got != "codex" {
		t.Fatalf("%q", got)
	}
	if safePart("a/b") == safePart("a_b") {
		t.Fatal("a/b and a_b must not collide")
	}
	if got := safePart(""); got != "~cbf29ce484222325" {
		t.Fatalf("empty -> %q", got)
	}
}

func TestAgyFallbackOrderOwnThenOtherHostThenNone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.models
	one := func(id string) []any { return []any{map[string]any{"id": id}} }
	localOld := map[string]any{"kind": "agy", "host": "local", "source": "agy-cli", "fetched_at": "2026-11-19T00:00:00Z", "models": one("gemini-4-neon-medium")}
	localNew := map[string]any{"kind": "agy", "host": "local", "source": "agy-cli", "fetched_at": "2026-11-20T00:00:00Z", "models": one("gemini-4-argon-high")}
	codex := map[string]any{"kind": "codex", "host": "other", "source": "codex-app-server", "fetched_at": "2026-11-21T00:00:00Z", "models": one("gpt-6.1-sol")}
	empty := map[string]any{"kind": "agy", "host": "lab", "source": "agy-cli", "fetched_at": "2026-11-22T00:00:00Z", "models": []any{}}
	if _, ok := m.fallbackLastKnown(ctx, "m4p", "agy", strPtrOf("ag1")); ok {
		t.Fatal("nothing saved must be none")
	}
	m.saveLastKnown(ctx, "local", "agy", nil, localOld)
	m.saveLastKnown(ctx, "local", "agy", strPtrOf("ag1"), localNew)
	m.saveLastKnown(ctx, "other", "codex", nil, codex)
	m.saveLastKnown(ctx, "lab", "agy", nil, empty)
	got, ok := m.fallbackLastKnown(ctx, "m4p", "agy", strPtrOf("ag1"))
	if !ok || got["source"] != "other-host" || got["source_host"] != "local" || got["host"] != "m4p" || got["stale"] != true {
		t.Fatalf("borrowed: %v", got)
	}
	if got["models"].([]any)[0].(map[string]any)["id"] != "gemini-4-argon-high" {
		t.Fatalf("newest non-empty local list expected: %v", got["models"])
	}
	own := map[string]any{"kind": "agy", "host": "m4p", "source": "agy-cli", "fetched_at": "2026-11-18T00:00:00Z", "models": one("gemini-3.8-flash-high")}
	m.saveLastKnown(ctx, "m4p", "agy", strPtrOf("ag1"), own)
	got, _ = m.fallbackLastKnown(ctx, "m4p", "agy", strPtrOf("ag1"))
	if got["host"] != "m4p" || got["source"] != "agy-cli" {
		t.Fatalf("own list must win: %v", got)
	}
	if _, ok := m.fallbackLastKnown(ctx, "m4p", "codex", nil); ok {
		t.Fatal("non-agy never borrows from another host")
	}
}

func TestAgySiblingBorrowsOnlyTheSameIdentity(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.models
	ag1 := lastKnownBody("agy", "local", "agy-cli", "2026-11-20T00:00:00Z", "gemini-3.8-flash-high")
	def := lastKnownBody("agy", "local", "agy-cli", "2026-11-21T00:00:00Z", "gemini-4-neon-medium")
	m.saveLastKnown(ctx, "local", "agy", strPtrOf("ag1"), ag1)
	m.saveLastKnown(ctx, "local", "agy", nil, def)
	got, ok := m.loadAgySibling(ctx, "m4p", strPtrOf("ag1"))
	if !ok || got["models"].([]any)[0].(map[string]any)["id"] != "gemini-3.8-flash-high" {
		t.Fatalf("same identity: %v %v", got, ok)
	}
	if _, ok := m.loadAgySibling(ctx, "m4p", strPtrOf("ag2")); ok {
		t.Fatal("other identity must not borrow")
	}
	got, ok = m.loadAgySibling(ctx, "m4p", nil)
	if !ok || got["models"].([]any)[0].(map[string]any)["id"] != "gemini-4-neon-medium" {
		t.Fatalf("default account borrows default: %v", got)
	}
}

func TestAgyDefaultAccountFileIsAg0AndTheOldNameMigrates(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.models
	last := filepath.Join(r.dir, "models-last")
	if err := os.MkdirAll(last, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(last, "local-agy-"+safePart("")+".json")
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(legacy, mustEncode(t, lastKnownBody("agy", "local", "agy-cli", "2026-11-20T00:00:00Z", "gemini-4-neon-medium")))
	write(filepath.Join(last, "local-agy-ag1.json"), mustEncode(t, lastKnownBody("agy", "local", "agy-cli", "2026-11-20T00:00:00Z", "gemini-3.8-flash-high")))
	for _, id := range []*string{nil, strPtrOf("ag0"), strPtrOf("agy")} {
		if got := lastKnownPath(r.dir, "local", "agy", id); got != filepath.Join(last, "local-agy-ag0.json") {
			t.Fatalf("%v -> %s", id, got)
		}
	}
	got, ok := m.fallbackLastKnown(ctx, "local", "agy", nil)
	if !ok || got["models"].([]any)[0].(map[string]any)["id"] != "gemini-4-neon-medium" {
		t.Fatalf("migrated read: %v %v", got, ok)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("legacy file must be renamed away")
	}
	if _, err := os.Stat(filepath.Join(last, "local-agy-ag0.json")); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.fallbackLastKnown(ctx, "local", "agy", strPtrOf("ag1")); got["models"].([]any)[0].(map[string]any)["id"] != "gemini-3.8-flash-high" {
		t.Fatal("ag1 file untouched")
	}
	write(legacy, mustEncode(t, lastKnownBody("agy", "local", "agy-cli", "t", "stale")))
	m.saveLastKnown(ctx, "local", "agy", strPtrOf("ag0"), lastKnownBody("agy", "local", "agy-cli", "t", "gemini-4-argon-low"))
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("old file dropped when the new one exists")
	}
	if got, _ := m.fallbackLastKnown(ctx, "m4p", "agy", nil); got["models"].([]any)[0].(map[string]any)["id"] != "gemini-4-argon-low" {
		t.Fatal("other host borrows the ag0 list")
	}
	if got := lastKnownPath(r.dir, "local", "codex", nil); got != filepath.Join(last, "local-codex-"+safePart("")+".json") {
		t.Fatalf("codex path %s", got)
	}
}

func TestLastKnownRoundtripStaleAndIsolation(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.models
	a := map[string]any{"kind": "codex", "host": "local", "source": "codex-app-server", "fetched_at": "t1", "models": []any{map[string]any{"id": "gpt-6.1-sol"}}}
	b := map[string]any{"kind": "codex", "host": "local", "source": "codex-app-server", "fetched_at": "t2", "models": []any{map[string]any{"id": "other"}}}
	if _, ok := m.loadLastKnown(ctx, "local", "codex", nil); ok {
		t.Fatal("no file means none")
	}
	m.saveLastKnown(ctx, "local", "codex", nil, a)
	m.saveLastKnown(ctx, "local", "codex", strPtrOf("work"), b)
	m.saveLastKnown(ctx, "local", "codex", strPtrOf("a/b"), a)
	m.saveLastKnown(ctx, "local", "codex", strPtrOf("a_b"), b)
	got, ok := m.loadLastKnown(ctx, "local", "codex", nil)
	if !ok || got["stale"] != true || got["fetched_at"] != "t1" {
		t.Fatalf("roundtrip: %v", got)
	}
	if got, _ := m.loadLastKnown(ctx, "local", "codex", strPtrOf("work")); got["models"].([]any)[0].(map[string]any)["id"] != "other" {
		t.Fatal("identities must not overwrite each other")
	}
	info, err := os.Stat(lastKnownPath(r.dir, "local", "codex", nil))
	if err != nil || info.Mode().Perm() != fs.FileMode(0o600) {
		t.Fatalf("mode: %v %v", info, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(lastKnownPath(r.dir, "local", "codex", nil)))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("leftover tmp %s", e.Name())
		}
	}
	path := lastKnownPath(r.dir, "local", "codex", nil)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.loadLastKnown(ctx, "local", "codex", nil); ok {
		t.Fatal("corrupt file is none")
	}
	if err := os.WriteFile(path, []byte(`{"models": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.loadLastKnown(ctx, "local", "codex", nil); ok {
		t.Fatal("empty list is none")
	}
}

func TestFailedFetchServesLastKnownOrErrors(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.models.List(ctx, "local", "nope", nil, true); err == nil {
		t.Fatal("unknown kind without a saved list must error")
	}
	r.models.saveLastKnown(ctx, "local", "nope", nil, map[string]any{"kind": "nope", "host": "local", "source": "x", "fetched_at": "t0", "models": []any{map[string]any{"id": "m1"}}})
	v, err := r.models.List(ctx, "local", "nope", nil, true)
	if err != nil || v["stale"] != true || v["models"].([]any)[0].(map[string]any)["id"] != "m1" {
		t.Fatalf("served: %v %v", v, err)
	}
}

func TestListEvictsEntriesOlderThanTheTTL(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.cache.Put("local/agy/stale", map[string]any{"models": []any{}})
	r.clock.Advance(CacheTTL + time.Second)
	if _, err := r.models.List(ctx, "local", "agy", strPtrOf("fresh"), false); err != nil {
		t.Fatal(err)
	}
	keys := r.cache.Keys()
	if len(keys) != 1 || keys[0] != "local/agy/fresh" {
		t.Fatalf("keys=%v", keys)
	}
}

func TestAgyListWithoutADetectedBinaryIsTheStaticFallback(t *testing.T) {
	r := newRig(t)
	v, err := r.models.List(context.Background(), "local", "agy", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if v["source"] != "static" || len(v["models"].([]Model)) != 14 {
		t.Fatalf("%v", v["source"])
	}
}

func TestResolveLocalExeSkipsTheProbeForAPath(t *testing.T) {
	r := newRig(t)
	got, err := r.models.resolveLocalExe(context.Background(), "/opt/x/codex", time.Millisecond)
	if err != nil || got != "/opt/x/codex" {
		t.Fatalf("%q %v", got, err)
	}
	if len(r.exec.scripts) != 0 {
		t.Fatal("a path must not run a probe")
	}
}

func TestCodexListReadsTheAppServerAnswerAndIdentityConfig(t *testing.T) {
	r := newRig(t)
	r.tools.cached["local/codex"] = "/opt/codex"
	r.stdio.lines = []string{
		`{"id":1,"result":{}}`,
		`{"id":2,"result":{"data":[{"id":"gpt-6-luna","displayName":"Luna","isDefault":false},{"id":"gpt-6.1-sol","displayName":"Sol","isDefault":true}]}}`,
	}
	v, err := r.models.List(context.Background(), "local", "codex", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if v["source"] != "codex-app-server" {
		t.Fatalf("source %v", v["source"])
	}
	models := v["models"].([]Model)
	if len(models) != 2 || models[1]["is_default"] != true {
		t.Fatalf("%v", models)
	}
}

func TestCodexRemoteRPCBuildsTheAwkScriptAndReadsTheAnswer(t *testing.T) {
	r := newRig(t)
	r.tools.cached["m4p/codex"] = "codex"
	r.exec.routes = []execRoute{{contains: "app-server", out: `{"id":2,"result":{"data":[{"id":"gpt-6.1-sol"}]}}`}}
	models := r.models
	v, err := models.codexRPCIn(context.Background(), "m4p", nil, "model/list", map[string]any{"includeHidden": false})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.exec.scripts) != 1 || !strings.Contains(r.exec.scripts[0], `awk '{print} /"id":2[,}]/ {exit}'`) {
		t.Fatalf("script: %v", r.exec.scripts)
	}
	if _, ok := v.(map[string]any); !ok {
		t.Fatalf("%v", v)
	}
}

func TestGrokRemoteFetchEnrichesFromTheCacheFiles(t *testing.T) {
	r := newRig(t)
	r.tools.cached["m4p/grok"] = "grok"
	r.exec.routes = []execRoute{
		{contains: "models 2>/dev/null </dev/null", out: "Default model: grok-4.5\n  * grok-4.5 (default)\n"},
		{contains: "models_cache.json", out: `{"models":{"grok-4.5":{"info":{"reasoning_efforts":[{"value":"low"},{"value":"high","default":true}]}}}}`},
	}
	v, err := r.models.List(context.Background(), "m4p", "grok", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if v["source"] != "grok-cli" {
		t.Fatalf("source %v", v["source"])
	}
	first := v["models"].([]Model)[0]
	if first["default_effort"] != "high" {
		t.Fatalf("%v", first)
	}
}

func TestClaudeFetchUsesSettingsFileAndNeverErrors(t *testing.T) {
	r := newRig(t)
	r.exec.routes = []execRoute{{contains: "settings.json", out: `{"model":"sonnet","effortLevel":"high"}`}}
	v, err := r.models.List(context.Background(), "local", "claude", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if v["source"] != "static" {
		t.Fatalf("source %v", v["source"])
	}
	for _, m := range v["models"].([]Model) {
		if m["id"] == "sonnet" && m["is_default"] != true {
			t.Fatalf("sonnet must be default: %v", m)
		}
	}
}

func TestDisabledKindIsRefused(t *testing.T) {
	r := newRig(t)
	r.prefs.disabledKinds["local/claude"] = true
	if _, err := r.models.List(context.Background(), "local", "claude", nil, true); err == nil {
		t.Fatal("disabled kind must error")
	}
}

func mustEncode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLocalGrokReadsStdoutEvenOnNonzeroExit(t *testing.T) {
	r := newRig(t)
	r.tools.cached["local/grok"] = "grok"
	r.exec.routes = []execRoute{{contains: "models 2>/dev/null", out: "Default model: grok-4.5\n  * grok-4.5 (default)\n", exit: 1}}
	v, err := r.models.List(context.Background(), "local", "grok", nil, true)
	if err != nil {
		t.Fatalf("a nonzero exit with stdout must still parse: %v", err)
	}
	if v["source"] != "grok-cli" {
		t.Fatalf("source %v", v["source"])
	}
}
