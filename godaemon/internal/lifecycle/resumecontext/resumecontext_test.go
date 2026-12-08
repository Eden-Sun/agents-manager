package resumecontext

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

func obj(t *testing.T, raw string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func text(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func measured(t *testing.T, session string) map[string]any {
	return obj(t, `{"session_id":"`+session+`","model":{"id":"opus"},"context_window":{"used_percentage":42,"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":420000}},"prompt_cache":{"warm":true},"cost":{"total_cost_usd":12},"account_email":"x@example.com"}`)
}

func TestA21336MeasurementKeepsItsTokensAndNeverItsCompactWindowPercentage(t *testing.T) {
	v := measured(t, "s1")
	v["version"] = "2.1.336"
	v["context_window"] = obj(t, `{"used_percentage":42,"context_window_size":1000000,"total_input_tokens":285000}`)
	got, ok := snapshot(v, "s1", "opus")
	if !ok || text(t, got["context_window"]) != `{"context_window_size":1000000,"total_input_tokens":285000}` {
		t.Fatal(got)
	}
	v["context_window"] = obj(t, `{"used_percentage":42,"context_window_size":1000000}`)
	got, ok = snapshot(v, "s1", "opus")
	if !ok || text(t, got["context_window"]) != `{"context_window_size":1000000}` {
		t.Fatal(got)
	}
}

func TestRestoresOnlyContextWithStrictPayloadSessionIdentity(t *testing.T) {
	old := measured(t, "s1")
	restored, ok := snapshot(old, "s1", "opus")
	want := `{"_agm_context_model":"opus","_agm_resumed_context":"s1","context_window":{"context_window_size":1000000,"total_input_tokens":420000,"used_percentage":42},"session_id":"s1"}`
	if !ok || text(t, restored) != want {
		t.Fatal(text(t, restored))
	}
	if _, ok := snapshot(old, "s2", "opus"); ok {
		t.Fatal("other session")
	}
	legacy := measured(t, "s1")
	delete(legacy, "session_id")
	if _, ok := snapshot(legacy, "s1", "opus"); ok {
		t.Fatal("no payload identity")
	}
	conflicting := obj(t, want)
	conflicting[marker] = "other"
	if _, ok := snapshot(conflicting, "s1", "opus"); ok {
		t.Fatal("conflicting")
	}
	if _, ok := snapshot(obj(t, want), "s1", "opus"); !ok {
		t.Fatal("provisional data survives another resume")
	}
}

func restoredText(t *testing.T) string {
	v, _ := snapshot(measured(t, "s1"), "s1", "opus")
	return text(t, v)
}

func TestBlankRedrawPreservesContextUntilRealInputEvenRoundedZero(t *testing.T) {
	previous := restoredText(t)
	for _, pct := range []string{"null", "0"} {
		blank := obj(t, `{"session_id":"s1","context_window":{"used_percentage":`+pct+`,"total_input_tokens":0,"context_window_size":1000000},"model":{"id":"opus"}}`)
		RetainUntilUsage(blank, &previous)
		if got, _ := f64(blank, "context_window", "used_percentage"); got != 42 || blank[marker] != "s1" {
			t.Fatal(text(t, blank))
		}
	}
	for _, pct := range []string{"0", "23"} {
		raw := `{"session_id":"s1","context_window":{"total_input_tokens":300,"used_percentage":` + pct + `}}`
		fresh := obj(t, raw)
		RetainUntilUsage(fresh, &previous)
		if text(t, fresh) != text(t, obj(t, raw)) {
			t.Fatal(text(t, fresh))
		}
	}
	other := obj(t, `{"session_id":"other"}`)
	RetainUntilUsage(other, &previous)
	if _, ok := other["context_window"]; ok {
		t.Fatal("other session")
	}
}

func TestANewWindowOrModelInvalidatesTheOldRatioAndKeepsABarrier(t *testing.T) {
	previous := restoredText(t)
	for _, c := range []struct {
		model string
		size  int
	}{{"opus", 200000}, {"sonnet", 1000000}} {
		incoming := obj(t, fmt.Sprintf(`{"session_id":"s1","model":{"id":%q},"context_window":{"used_percentage":0,"total_input_tokens":0,"context_window_size":%d}}`, c.model, c.size))
		RetainUntilUsage(incoming, &previous)
		if _, ok := incoming[marker]; ok || incoming[invalidated] != "s1" {
			t.Fatal(text(t, incoming))
		}
		blank := obj(t, `{"session_id":"s1"}`)
		first := text(t, incoming)
		RetainUntilUsage(blank, &first)
		unidentified := obj(t, `{"context_window":{"used_percentage":0}}`)
		second := text(t, blank)
		RetainUntilUsage(unidentified, &second)
		if blank[invalidated] != "s1" || unidentified[invalidated] != "s1" {
			t.Fatal(second, text(t, unidentified))
		}
	}
	if !modelMatches("opus", "claude-opus-4-6") || modelMatches("opus[1m]", "opus") || modelMatches("claude-opus-4-6", "claude-opus-4-5") {
		t.Fatal("model matching")
	}
}

type env struct {
	t     *testing.T
	store *db.CoreStore
	raw   *sql.DB
}

func setup(t *testing.T) env {
	t.Helper()
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t'),('o','p','o','claude','h2','t');`)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return env{t, store, raw}
}

func (e env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.raw.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) row(id, bot, sid string, status any, at string) {
	e.t.Helper()
	e.exec("INSERT INTO runs (id, bot_id, state, native_session_id, status_json, started_at) VALUES (?,?,'stopped',?,?,?)", id, bot, sid, status, at)
}

func (e env) restore(run, session string, model *string) {
	e.t.Helper()
	if err := Restore(ctx, e.store, "b", run, session, model); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) run(id string) db.Run {
	e.t.Helper()
	var run *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, id)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return *run
}

func (e env) pct(id string) float64 {
	e.t.Helper()
	s := e.run(id).StatusJSON
	if s == nil {
		return -1
	}
	v, _ := f64(obj(e.t, *s), "context_window", "used_percentage")
	return v
}

func window(session string, pct int) string {
	return fmt.Sprintf(`{"session_id":%q,"model":{"id":"opus"},"context_window":{"used_percentage":%d,"context_window_size":1000000}}`, session, pct)
}

func ptr(s string) *string { return &s }

func TestHistoryLookupIsScopedAndRejectsSessionModelAndUnknownIdentity(t *testing.T) {
	e := setup(t)
	e.row("old", "b", "same", window("same", 42), "2026-09-01")
	e.row("empty", "b", "same", window("same", 0), "2026-09-02")
	e.row("other-session", "b", "other", window("other", 77), "2026-09-03")
	e.row("other-bot", "o", "same", window("same", 99), "2026-09-04")
	e.row("wrong-payload", "b", "same", window("other", 77), "2026-09-05")
	e.row("new", "b", "same", nil, "2026-09-06")
	e.restore("new", "same", ptr("opus"))
	if e.pct("new") != 42 || !IsRestored(e.run("new").StatusJSON) {
		t.Fatal(e.pct("new"))
	}
	for _, model := range []*string{ptr("sonnet"), ptr("opus[1m]"), nil} {
		e.exec("UPDATE runs SET status_json=NULL WHERE id='new'")
		e.restore("new", "same", model)
		if e.pct("new") != -1 {
			t.Fatal("changed or unknown model")
		}
	}
	e.restore("new", "missing", ptr("opus"))
	e.row("legacy", "b", "legacy", `{"model":{"id":"opus"},"context_window":{"used_percentage":77}}`, "2026-09-07")
	e.restore("new", "legacy", ptr("opus"))
	if e.pct("new") != -1 {
		t.Fatal("unknown identity")
	}
}

func TestACompactBoundarySurvivesRestoreStopAndAnotherRestore(t *testing.T) {
	e := setup(t)
	e.row("a", "b", "same", window("same", 42), "2026-09-01")
	e.row("b1", "b", "same", nil, "2026-09-02")
	e.restore("b1", "same", ptr("opus"))
	if e.pct("b1") != 42 {
		t.Fatal(e.pct("b1"))
	}
	if err := OnIdentity(ctx, e.store, e.run("b1"), nil, true); err != nil {
		t.Fatal(err)
	}
	e.row("c", "b", "same", nil, "2026-09-03")
	e.restore("c", "same", ptr("opus"))
	c := obj(t, *e.run("c").StatusJSON)
	if _, ok := c["context_window"]; ok || c[invalidated] != "same" {
		t.Fatal(text(t, c))
	}
	blank := obj(t, `{"session_id":"same","context_window":{"used_percentage":0}}`)
	RetainUntilUsage(blank, e.run("c").StatusJSON)
	e.exec("UPDATE runs SET status_json=? WHERE id='c'", text(t, blank))
	e.row("d", "b", "same", nil, "2026-09-04")
	e.restore("d", "same", ptr("opus"))
	if got := obj(t, *e.run("d").StatusJSON); got["context_window"] != nil {
		t.Fatal(text(t, got))
	}
	e.exec("UPDATE runs SET status_json=? WHERE id='c'", window("same", 7))
	e.exec("UPDATE runs SET status_json=NULL WHERE id='d'")
	e.restore("d", "same", ptr("opus"))
	if e.pct("d") != 7 {
		t.Fatal(e.pct("d"))
	}
}

func TestHistoryLookupDoesNotReadPast64Candidates(t *testing.T) {
	e := setup(t)
	e.row("old", "b", "same", window("same", 42), "0000")
	for i := range candidates {
		e.row(fmt.Sprintf("empty-%03d", i), "b", "same", nil, fmt.Sprintf("1000-%03d", i))
	}
	e.row("new", "b", "same", nil, "9999")
	e.restore("new", "same", ptr("opus"))
	if e.pct("new") != -1 {
		t.Fatal(e.pct("new"))
	}
}
