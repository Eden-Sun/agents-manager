package pickapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeModel struct {
	calls int
	reply string
	err   *claudeapi.Error
}

func (f *fakeModel) Complete(context.Context, claudeapi.UseRequest, claudeapi.Options) (claudeapi.Reply, *claudeapi.Error) {
	f.calls++
	return claudeapi.Reply{Text: f.reply, StopReason: "end_turn"}, f.err
}

type quotas map[string]qm.Quota

func (q quotas) Get(k string) (qm.Quota, bool) { v, ok := q[k]; return v, ok }
func (quotas) IsStale(string) bool             { return false }
func (quotas) NoFiveHour(string) bool          { return false }

type rig struct {
	t     *testing.T
	d     *Deps
	model *fakeModel
}

const sparing = `{"use":"sparing","reserve_pct":20,"near_reset":null,"deny_models":[],"prefer_model":"","small_tasks_only":false,"not_understood":["看心情"]}`

func newRig(t *testing.T) *rig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[claude_api]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	model := &fakeModel{reply: sparing}
	sonnet := "claude-sonnet-5"
	core, _ := testdb.ShadowStore(t, "")
	d := &Deps{Config: store, API: model, Store: core, Now: func() time.Time { return now },
		Use: func(context.Context) UseState { return UseState{Enabled: true} },
		Models: func(context.Context, string, string, *string) ([]string, error) {
			return []string{"sonnet", "opus"}, nil
		},
		Executors: func(context.Context) ([]pickrules.Candidate, error) {
			return []pickrules.Candidate{{ID: "a", Kind: "claude", Key: "claude", Model: &sonnet}, {ID: "b", Kind: "claude", Key: "claude:cc1", Model: &sonnet}}, nil
		},
		ProjectExecutors: func(_ context.Context, project string) ([]pickrules.Candidate, error) {
			if project != "p1" {
				return nil, nil
			}
			return []pickrules.Candidate{
				{ID: "a", Name: "one", Kind: "claude", Key: "claude", Model: &sonnet, State: pickrules.StateBusy, Tie: 2},
				{ID: "c", Name: "off", Kind: "claude", Key: "claude", Model: &sonnet, State: pickrules.StateIdle, Tie: 1, Excluded: pickrules.ExcludedDisabled},
				{ID: "d", Name: "two", Kind: "claude", Key: "claude", Model: &sonnet, State: pickrules.StateIdle, Tie: 0},
			}, nil
		},
		Quotas: quotas{"claude": {UpdatedAt: stamp, SevenDay: &qm.Window{UsedPct: 10}}},
		Log:    &pickrules.Log{Path: filepath.Join(t.TempDir(), "picks.jsonl")}}
	if err := Configure(*d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	return &rig{t, d, model}
}

func (r *rig) call(h handler, method, target, body string, pathID string) (int, map[string]any) {
	r.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", pathID)
	w := httptest.NewRecorder()
	serve(h).ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		r.t.Fatal(w.Body.String())
	}
	return w.Code, out
}

func (r *rig) put(body string) (map[string]any, map[string]any) {
	r.t.Helper()
	code, out := r.call(put, http.MethodPut, "/api/executor-rules", body, "")
	if code != http.StatusOK {
		r.t.Fatal(code, out)
	}
	return out["rule"].(map[string]any), out["compile"].(map[string]any)
}

func TestATextIsCompiledOnceAndHandEditedChipsSurvive(t *testing.T) {
	r := newRig(t)
	rule, compile := r.put(`{"key":"claude:cc1","pool":"main","text":"少用"}`)
	fields := rule["fields"].(map[string]any)
	if r.model.calls != 1 || compile["called"] != true || rule["compiled"] != true || fields["use"] != "sparing" || fields["not_understood"].([]any)[0] != "看心情" {
		t.Fatal(rule, compile)
	}
	if _, compile = r.put(`{"key":"claude:cc1","pool":"main","text":"少用"}`); r.model.calls != 1 || compile["called"] != false {
		t.Fatal("an unchanged text must not call the model", r.model.calls)
	}
	rule, _ = r.put(`{"key":"claude:cc1","pool":"main","fields":{"use":"never","reserve_pct":20}}`)
	if r.model.calls != 1 || rule["fields"].(map[string]any)["use"] != "never" || rule["edited"].([]any)[0] != "use" || len(rule["edited"].([]any)) != 1 ||
		rule["fields"].(map[string]any)["not_understood"] == nil {
		t.Fatal(rule)
	}
	r.model.reply = strings.Replace(sparing, `"reserve_pct":20`, `"reserve_pct":5`, 1)
	rule, _ = r.put(`{"key":"claude:cc1","pool":"main","text":"更少用"}`)
	fields = rule["fields"].(map[string]any)
	if r.model.calls != 2 || fields["use"] != "never" || fields["reserve_pct"] != float64(5) {
		t.Fatal(rule)
	}
	rule, _ = r.put(`{"key":"claude:cc1","pool":"main","reset_edits":true}`)
	if r.model.calls != 3 || rule["fields"].(map[string]any)["use"] != "sparing" || len(rule["edited"].([]any)) != 0 {
		t.Fatal(rule)
	}
}

func TestAFailedCompileKeepsTheOldFieldsAndShowsNotCompiled(t *testing.T) {
	r := newRig(t)
	r.put(`{"key":"claude","pool":"main","text":"少用"}`)
	r.model.err = &claudeapi.Error{Kind: claudeapi.KindBudget}
	rule, compile := r.put(`{"key":"claude","pool":"main","text":"不要用"}`)
	if compile["error"] != string(claudeapi.KindBudget) || rule["compiled"] != false || rule["text"] != "不要用" || rule["fields"].(map[string]any)["use"] != "sparing" {
		t.Fatal(rule, compile)
	}
	code, out := r.call(list, http.MethodGet, "/api/executor-rules", "", "")
	accounts := out["accounts"].([]any)
	if code != 200 || len(out["rules"].([]any)) != 1 || len(accounts) != 2 || accounts[0].(map[string]any)["left_pct"] != float64(90) || accounts[1].(map[string]any)["left_pct"] != nil {
		t.Fatal(code, out)
	}
	r.model.err = nil
	if rule, _ = r.put(`{"key":"claude","pool":"main","text":"不要用"}`); rule["compiled"] != true {
		t.Fatal("the same text is retried after a failure", rule)
	}
}

func TestBadInputAndDelete(t *testing.T) {
	r := newRig(t)
	for _, body := range []string{`{"key":"claude","pool":"nope","text":"x"}`, `{"key":"claude","pool":"main"}`,
		`{"key":"claude","pool":"main","fields":{"use":"shred"}}`} {
		if code, out := r.call(put, http.MethodPut, "/api/executor-rules", body, ""); code != http.StatusBadRequest {
			t.Fatal(body, code, out)
		}
	}
	if r.model.calls != 0 {
		t.Fatal(r.model.calls)
	}
	r.put(`{"key":"claude","pool":"main","text":"少用"}`)
	if code, _ := r.call(remove, http.MethodDelete, "/api/executor-rules?key=claude&pool=main", "", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := r.call(remove, http.MethodDelete, "/api/executor-rules?key=claude&pool=main", "", ""); code != 404 {
		t.Fatal(code)
	}
}

func TestPreviewAndShadowMarks(t *testing.T) {
	r := newRig(t)
	r.put(`{"key":"claude","pool":"main","fields":{"small_tasks_only":true}}`)
	_, out := r.call(preview, http.MethodGet, "/api/executor-rules/preview", "", "")
	first := func(k string) any { return out[k].([]any)[0].(map[string]any)["bot_id"] }
	if first("small") != "a" || first("hard") != "b" {
		t.Fatal(out)
	}
	for _, row := range []pickrules.Row{{Actual: "a", Choice: "a"}, {Actual: "a", Choice: "b"}, {}} {
		if err := r.d.Log.Append(row); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := r.d.Log.Rows()
	if err != nil || len(stored) != 3 {
		t.Fatal(stored, err)
	}
	second := strconv.FormatInt(stored[1].ID, 10)
	if code, o := r.call(mark, http.MethodPut, "/x", `{"mark":"rule"}`, second); code != 200 {
		t.Fatal(code, o)
	}
	if code, _ := r.call(mark, http.MethodPut, "/x", `{"mark":"both"}`, second); code != 400 {
		t.Fatal(code)
	}
	if code, _ := r.call(mark, http.MethodPut, "/x", `{"mark":"rule"}`, "9"); code != 404 {
		t.Fatal(code)
	}
	_, out = r.call(shadow, http.MethodGet, "/x", "", "")
	s := out["summary"].(map[string]any)
	if s["total"] != float64(3) || s["agree"] != float64(1) || s["marked"] != float64(1) || s["rule_right"] != float64(1) ||
		out["rows"].([]any)[1].(map[string]any)["mark"] != "rule" {
		t.Fatal(out)
	}
}

func (r *rig) raw(target string) string {
	r.t.Helper()
	w := httptest.NewRecorder()
	serve(preview).ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != http.StatusOK {
		r.t.Fatal(w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestPreviewWithoutAProjectKeepsItsExactBytes(t *testing.T) {
	r := newRig(t)
	const want = `{"hard":[{"bot_id":"a","key":"claude","pool":"main","model":"claude-sonnet-5","class":"normal","left_pct":90},{"bot_id":"b","key":"claude:cc1","pool":"main","model":"claude-sonnet-5","class":"normal"}],"order":["use","state","quota_pace","prefer_model"],"small":[{"bot_id":"a","key":"claude","pool":"main","model":"claude-sonnet-5","class":"normal","left_pct":90},{"bot_id":"b","key":"claude:cc1","pool":"main","model":"claude-sonnet-5","class":"normal"}]}`
	if got := r.raw("/api/executor-rules/preview"); got != want {
		t.Fatalf("%q", got)
	}
}

func TestPreviewOfAProjectRanksEveryBotWithItsStateAndRank(t *testing.T) {
	r := newRig(t)
	want := func(out map[string]any, hasRules bool) {
		t.Helper()
		if out["has_rules"] != hasRules {
			t.Fatal(out)
		}
		for _, size := range []string{"small", "hard"} {
			var got []string
			for _, row := range out[size].([]any) {
				c := row.(map[string]any)
				got = append(got, fmt.Sprint(c["bot_id"], c["name"], c["state"], c["rank"], c["drop"], c["left_pct"]))
			}
			if strings.Join(got, ";") != "dtwoidle1 <nil> 90;aonebusy2 <nil> 90;coffidle<nil>disabled90" {
				t.Fatal(size, got)
			}
		}
	}
	_, out := r.call(preview, http.MethodGet, "/api/executor-rules/preview?project_id=p1", "", "")
	want(out, false)
	r.put(`{"key":"claude:cc1","pool":"main","fields":{"use":"sparing"}}`)
	_, out = r.call(preview, http.MethodGet, "/api/executor-rules/preview?project_id=p1", "", "")
	want(out, true)
	if got := r.raw("/api/executor-rules/preview?project_id=none"); got != `{"hard":[],"has_rules":true,"order":["use","state","quota_pace","prefer_model"],"small":[]}` {
		t.Fatal(got)
	}
}

func TestPreviewKeepsTheLiveVerdictOfAJudgedCandidate(t *testing.T) {
	r := newRig(t)
	deps := *r.d
	deps.Quotas = quotas{"claude": {UpdatedAt: r.d.Now().Format(time.RFC3339), SevenDay: &qm.Window{UsedPct: 100}}}
	deps.ProjectExecutors = func(context.Context, string) ([]pickrules.Candidate, error) {
		return []pickrules.Candidate{{ID: "a", Kind: "claude", Key: "claude", State: pickrules.StateIdle, Judged: true}}, nil
	}
	Reset()
	if err := Configure(deps); err != nil {
		t.Fatal(err)
	}
	_, out := r.call(preview, http.MethodGet, "/api/executor-rules/preview?project_id=p1", "", "")
	if row := out["small"].([]any)[0].(map[string]any); row["drop"] != nil {
		t.Fatal(row)
	}
}

func TestPreviewRanksABotOfAnotherTierAsNotFirst(t *testing.T) {
	r := newRig(t)
	r.put(`{"key":"claude:cc1","pool":"main","fields":{"use":"first"}}`)
	deps := *r.d
	deps.ProjectExecutors = func(context.Context, string) ([]pickrules.Candidate, error) {
		return []pickrules.Candidate{{ID: "a", Kind: "claude", Key: "claude:cc1", State: pickrules.StateIdle, Tie: 1, OffTier: true},
			{ID: "b", Kind: "claude", Key: "claude", State: pickrules.StateIdle}}, nil
	}
	Reset()
	if err := Configure(deps); err != nil {
		t.Fatal(err)
	}
	_, out := r.call(preview, http.MethodGet, "/api/executor-rules/preview?project_id=p1", "", "")
	if row := out["small"].([]any)[0].(map[string]any); row["bot_id"] != "b" {
		t.Fatal(out)
	}
}
