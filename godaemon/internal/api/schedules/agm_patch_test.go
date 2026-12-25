package schedules

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const agmSeedSpec = `{"mode":"weekly","time":"08:55","weekdays":[0,1,2,3,4],"slots":[{"time":"08:55","label":"早","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}]}`

const agmPatchSeed = `
INSERT INTO projects (id, label, path, created_at) VALUES ('p1','P','/tmp/p','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, name, project_id, kind, role, managed_by, hook_token, created_at) VALUES ('sched1','S','p1','claude','scheduler','user','tok-sched-0123456789abcdef0123456789ab','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, name, project_id, kind, role, managed_by, hook_token, created_at) VALUES ('agm1','AGM','p1','claude','','user','tok-agm01-0123456789abcdef0123456789ab','2026-01-01T00:00:00.000Z');
INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM','agm1','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, name, project_id, kind, role, managed_by, hook_token, created_at) VALUES ('plain1','PL','p1','claude','','user','tok-plain-0123456789abcdef0123456789ab','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, name, project_id, kind, role, managed_by, hook_token, created_at) VALUES ('mgr1','MGR','p1','claude','manager','user','tok-mgr01-0123456789abcdef0123456789ab','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, name, project_id, kind, role, managed_by, hook_token, created_at) VALUES ('exec1','EX','p1','claude','executor','user','tok-exec1-0123456789abcdef0123456789ab','2026-01-01T00:00:00.000Z');
INSERT INTO schedules (id, code_no, project_id, bot_id, mode, tz, name, prompt, spec_json, next_due, enabled, generation, created_at, updated_at) VALUES ('s1', 7, 'p1','sched1','weekly','UTC','打卡','打卡', '` + agmSeedSpec + `', '2026-12-28T00:55:00.000Z', 1, 1, '2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, merged_count, created_at, updated_at) VALUES ('o1','s1','scheduled','2026-12-02T09:00:00.000Z',1,'sched1','打卡','pending',0,'2026-12-02T09:00:00.000Z','2026-12-02T09:00:00.000Z');
`

func setupAgmPatch(t *testing.T) *db.CoreStore {
	t.Helper()
	store, _ := testdb.ShadowStore(t, agmPatchSeed)
	d, _ := schedulestest.Deps(context.Background())
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	Configure(store, schedules.NewRunner(store, host), host)
	t.Cleanup(Reset)
	dir, ro := testdb.Fresh(t, agmPatchSeed)
	depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(handlerToken)})
	return store
}

func agmHeaders() []string {
	return []string{"X-AM-Bot-Id", "agm1", "X-AM-Bot-Token", "tok-agm01-0123456789abcdef0123456789ab"}
}

func scheduleRow(t *testing.T, store *db.CoreStore) (string, string, int64, int64, string, string) {
	t.Helper()
	var specJSON, tz, prompt, botID string
	var enabled, generation int64
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT spec_json, tz, enabled, generation, prompt, bot_id FROM schedules WHERE id = 's1'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("schedule s1 not found")
		}
		return rows.Scan(&specJSON, &tz, &enabled, &generation, &prompt, &botID)
	})
	if err != nil {
		t.Fatal(err)
	}
	return specJSON, tz, enabled, generation, prompt, botID
}

func occ1Status(t *testing.T, store *db.CoreStore) string {
	t.Helper()
	var status string
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT status FROM schedule_occurrences WHERE id = 'o1'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("occurrence o1 not found")
		}
		return rows.Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestAgmPatchPrincipals(t *testing.T) {
	skipSpec := strings.TrimSuffix(agmSeedSpec, "}") + `,"holidays":"skip"}`
	cases := []struct {
		name    string
		headers []string
		body    string
		want    int
	}{
		{"agm spec", agmHeaders(), `{"spec":` + skipSpec + `}`, http.StatusOK},
		{"agm cased spec key", agmHeaders(), `{"Spec":` + skipSpec + `}`, http.StatusOK},
		{"agm tz", agmHeaders(), `{"tz":"Asia/Taipei"}`, http.StatusOK},
		{"agm enabled", agmHeaders(), `{"enabled":false}`, http.StatusOK},
		{"user prompt", []string{"X-AM-Token", handlerToken}, `{"prompt":"新提示"}`, http.StatusOK},
		{"plain bot", []string{"X-AM-Bot-Id", "plain1", "X-AM-Bot-Token", "tok-plain-0123456789abcdef0123456789ab"}, `{"spec":` + skipSpec + `}`, http.StatusForbidden},
		{"manager bot", []string{"X-AM-Bot-Id", "mgr1", "X-AM-Bot-Token", "tok-mgr01-0123456789abcdef0123456789ab"}, `{"spec":` + skipSpec + `}`, http.StatusForbidden},
		{"executor bot", []string{"X-AM-Bot-Id", "exec1", "X-AM-Bot-Token", "tok-exec1-0123456789abcdef0123456789ab"}, `{"spec":` + skipSpec + `}`, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := setupAgmPatch(t)
			w := send(http.MethodPatch, "/api/schedules/s1", tc.body, tc.headers...)
			if w.Code != tc.want {
				t.Fatalf("PATCH = %d %s, want %d", w.Code, w.Body, tc.want)
			}
			if tc.want == http.StatusForbidden && !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
				t.Fatalf("refusal must be user_only: %s", w.Body)
			}
			if strings.Contains(tc.name, "agm spec") {
				specJSON, _, _, _, _, _ := scheduleRow(t, store)
				want := strings.TrimSuffix(agmSeedSpec, "}") + `,"holidays":"skip"}`
				if specJSON != want {
					t.Fatalf("stored spec must differ only by holidays:\n got %s\nwant %s", specJSON, want)
				}
			}
			if strings.Contains(tc.name, "cased") {
				specJSON, _, _, _, _, _ := scheduleRow(t, store)
				if specJSON != agmSeedSpec {
					t.Fatalf("cased Spec key is ignored by the decoder, stored spec must stay unchanged: %s", specJSON)
				}
			}
		})
	}
}

func TestAgmPatchForbiddenFieldsRefusedAndOpenRunUntouched(t *testing.T) {
	skipSpec := strings.TrimSuffix(agmSeedSpec, "}") + `,"holidays":"skip"}`
	bodies := []string{
		`{"prompt":"x"}`,
		`{"prompt":null}`,
		`{"prompt":""}`,
		`{"name":"打卡"}`,
		`{"bot_id":"sched1"}`,
		`{"notify":1}`,
		`{"clear_after":true}`,
		`{"from_base":false}`,
		`{"retry_count":1}`,
		`{"retry_interval_mins":1}`,
		`{"retry_deadline_mins":1}`,
		`{"bogus":1}`,
		`{"Prompt":"x"}`,
		`{"PROMPT":"x"}`,
		`{"spec":` + skipSpec + `,"prompt":"x"}`,
		`{"tz":"UTC","name":"x"}`,
		`{"spec":` + skipSpec + `,"spec":` + skipSpec + `}`,
		`{"tz":"UTC","TZ":"Asia/Taipei"}`,
		`[null,"new prompt"]`,
		`{"tz":"Asia/Taipei"}{"prompt":"x"}`,
		`{"tz":"Asia/Taipei"} garbage`,
		`null`,
		`42`,
		`"text"`,
		``,
	}
	for i, body := range bodies {
		t.Run(string(rune('a'+i)), func(t *testing.T) {
			store := setupAgmPatch(t)
			w := send(http.MethodPatch, "/api/schedules/s1", body, agmHeaders()...)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
				t.Fatalf("body %s: got %d %s, want 403 user_only", body, w.Code, w.Body)
			}
			specJSON, tz, enabled, generation, prompt, botID := scheduleRow(t, store)
			if specJSON != agmSeedSpec || tz != "UTC" || enabled != 1 || generation != 1 || prompt != "打卡" || botID != "sched1" {
				t.Fatalf("refused PATCH must write nothing: spec=%s tz=%s enabled=%d gen=%d prompt=%s bot=%s", specJSON, tz, enabled, generation, prompt, botID)
			}
			if got := occ1Status(t, store); got != "pending" {
				t.Fatalf("open run must not be stopped by a refused PATCH: status=%s", got)
			}
		})
	}
}

func TestPatchRestrictedWithoutAnyRoleLookup(t *testing.T) {
	cases := []struct {
		p    auth.Principal
		ok   bool
		want bool
	}{
		{auth.Principal{}, false, true},
		{auth.Principal{Kind: auth.Unauthenticated}, true, true},
		{auth.Principal{Kind: auth.Bot, BotID: "agm1"}, true, true},
		{auth.Principal{Kind: auth.Service, ServiceID: "svc"}, true, true},
		{auth.Principal{Kind: auth.Child, ChildID: "c1"}, true, true},
		{auth.Principal{Kind: auth.User}, true, false},
	}
	for _, tc := range cases {
		if got := patchRestricted(tc.p, tc.ok); got != tc.want {
			t.Fatalf("patchRestricted(%+v, %v) = %v, want %v", tc.p, tc.ok, got, tc.want)
		}
	}
}

func TestCheckPatchBodyStrictObjectOnly(t *testing.T) {
	cases := []struct {
		body string
		want patchBodyVerdict
	}{
		{`{"tz":"UTC"}`, patchBodyOK},
		{`{"spec":{"mode":"daily"}}`, patchBodyOK},
		{`{"enabled":false}`, patchBodyOK},
		{`{}`, patchBodyOK},
		{`[null,"new prompt"]`, patchBodyForbidden},
		{`{"tz":"UTC"}{"prompt":"x"}`, patchBodyForbidden},
		{`{"tz":"UTC"} garbage`, patchBodyForbidden},
		{`null`, patchBodyForbidden},
		{`42`, patchBodyForbidden},
		{`"text"`, patchBodyForbidden},
		{``, patchBodyForbidden},
		{"   \n\t", patchBodyForbidden},
		{`{"prompt":"x"}`, patchBodyForbidden},
		{`{"Prompt":"x"}`, patchBodyForbidden},
		{`{"tz":"a","TZ":"b"}`, patchBodyForbidden},
		{`{"spec":{"x":1e999},"prompt":"new"}`, patchBodyForbidden},
		{`{"tz":"UTC","spec":{"x":1e999}}`, patchBodyOK},
		{`{`, patchBodyBroken},
		{`{"tz":}`, patchBodyBroken},
		{`{"prompt":`, patchBodyForbidden},
	}
	for _, tc := range cases {
		if got := checkPatchBody([]byte(tc.body)); got != tc.want {
			t.Fatalf("checkPatchBody(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestAgmPatchBrokenJSONStays400AndWritesNothing(t *testing.T) {
	store := setupAgmPatch(t)
	w := send(http.MethodPatch, "/api/schedules/s1", `{"tz":`, agmHeaders()...)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("broken JSON = %d %s, want 400", w.Code, w.Body)
	}
	specJSON, tz, enabled, generation, prompt, botID := scheduleRow(t, store)
	if specJSON != agmSeedSpec || tz != "UTC" || enabled != 1 || generation != 1 || prompt != "打卡" || botID != "sched1" {
		t.Fatalf("broken JSON must write nothing: spec=%s tz=%s enabled=%d gen=%d prompt=%s bot=%s", specJSON, tz, enabled, generation, prompt, botID)
	}
	if got := occ1Status(t, store); got != "pending" {
		t.Fatalf("open run must survive broken JSON: status=%s", got)
	}
}

func TestAgmPatchHugeNumberSpecCannotSmugglePrompt(t *testing.T) {
	store := setupAgmPatch(t)
	body := `{"spec":{"mode":"weekly","time":"09:00","weekdays":[0,1,2,3,4],"slots":[{"time":"09:00","label":"","x":1e999}]},"prompt":"new"}`
	w := send(http.MethodPatch, "/api/schedules/s1", body, agmHeaders()...)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
		t.Fatalf("smuggled prompt body = %d %s, want 403 user_only", w.Code, w.Body)
	}
	specJSON, tz, enabled, generation, prompt, botID := scheduleRow(t, store)
	if specJSON != agmSeedSpec || tz != "UTC" || enabled != 1 || generation != 1 || prompt != "打卡" || botID != "sched1" {
		t.Fatalf("refused PATCH must write nothing: spec=%s tz=%s enabled=%d gen=%d prompt=%s bot=%s", specJSON, tz, enabled, generation, prompt, botID)
	}
	if got := occ1Status(t, store); got != "pending" {
		t.Fatalf("open run must survive: status=%s", got)
	}
}

func TestAgmPatchHugeNumberSpecWithoutPromptPassesGate(t *testing.T) {
	setupAgmPatch(t)
	body := `{"tz":"UTC","enabled":true,"spec":{"mode":"weekly","time":"08:55","weekdays":[0,1,2,3,4],"slots":[{"time":"08:55","label":"早","until":"09:00","x":1e999},{"time":"09:00","label":"晚","until":"09:05"}]}}`
	w := send(http.MethodPatch, "/api/schedules/s1", body, agmHeaders()...)
	if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), `"reason":"user_only"`) {
		t.Fatalf("valid huge-number spec must pass the gate, got %d %s", w.Code, w.Body)
	}
}

func TestAgmPatchUnknownScheduleRefusedBeforeWrite(t *testing.T) {
	setupAgmPatch(t)
	w := send(http.MethodPatch, "/api/schedules/nope", `{"tz":"Asia/Taipei"}`, agmHeaders()...)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown schedule = %d %s, want 404 from the before-read", w.Code, w.Body)
	}
}

func agmSpecWithSlots(slots string, holidays bool) string {
	suffix := ""
	if holidays {
		suffix = `,"holidays":"skip"`
	}
	return `{"spec":{"mode":"weekly","time":"08:55","weekdays":[0,1,2,3,4],"slots":[` + slots + `]` + suffix + `}}`
}

func TestAgmPatchSlotLabelChangesRefused(t *testing.T) {
	kept := `{"time":"08:55","label":"早","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`
	bodies := map[string]string{
		"changed label alone":         agmSpecWithSlots(`{"time":"08:55","label":"新","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`, false),
		"changed label with holidays": agmSpecWithSlots(`{"time":"08:55","label":"新","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`, true),
		"kept slot takes other label": agmSpecWithSlots(`{"time":"08:55","label":"晚","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`, false),
		"new slot with new label":     agmSpecWithSlots(kept+`,{"time":"10:00","label":"新"}`, false),
		"kept slot label cleared":     agmSpecWithSlots(`{"time":"08:55","label":"","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`, false),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			store := setupAgmPatch(t)
			w := send(http.MethodPatch, "/api/schedules/s1", body, agmHeaders()...)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
				t.Fatalf("got %d %s, want 403 user_only", w.Code, w.Body)
			}
			specJSON, tz, enabled, generation, prompt, botID := scheduleRow(t, store)
			if specJSON != agmSeedSpec || tz != "UTC" || enabled != 1 || generation != 1 || prompt != "打卡" || botID != "sched1" {
				t.Fatalf("refused label change must write nothing: spec=%s tz=%s enabled=%d gen=%d prompt=%s bot=%s", specJSON, tz, enabled, generation, prompt, botID)
			}
			if got := occ1Status(t, store); got != "pending" {
				t.Fatalf("open run must survive: status=%s", got)
			}
		})
	}
}

func TestAgmPatchSlotLabelAllowedChanges(t *testing.T) {
	kept := `{"time":"08:55","label":"早","until":"09:00"},{"time":"09:00","label":"晚","until":"09:05"}`
	bodies := map[string]string{
		"holidays only labels kept": agmSpecWithSlots(kept, true),
		"new slot empty label":      agmSpecWithSlots(kept+`,{"time":"10:00","label":""}`, false),
		"new slot existing label":   agmSpecWithSlots(kept+`,{"time":"10:00","label":"晚"}`, false),
		"moved slot existing label": agmSpecWithSlots(`{"time":"08:55","label":"早","until":"09:00"},{"time":"09:30","label":"晚","until":"09:35"}`, false),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			setupAgmPatch(t)
			w := send(http.MethodPatch, "/api/schedules/s1", body, agmHeaders()...)
			if w.Code != http.StatusOK {
				t.Fatalf("got %d %s, want 200", w.Code, w.Body)
			}
		})
	}
}

func captureSlog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	fn()
	return buf.String()
}

func TestLogRestrictedPatchCancelledContextStillReadsAfter(t *testing.T) {
	before := &schedules.Schedule{ID: "s1", CodeNo: 7, TZ: "UTC", Enabled: 1, SpecJSON: agmSeedSpec}
	head := func(ctx context.Context, _ string) (*schedules.Schedule, *apierr.Error) {
		if err := ctx.Err(); err != nil {
			return nil, &apierr.Error{Status: http.StatusInternalServerError, Body: map[string]any{"error": "ctx"}}
		}
		return &schedules.Schedule{ID: "s1", CodeNo: 7, TZ: "Asia/Taipei", Enabled: 1, SpecJSON: "NEW_SPEC"}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := captureSlog(t, func() {
		logRestrictedPatch(ctx, head, auth.Principal{Kind: auth.Bot, BotID: "agm1"}, before, schedules.PatchInput{})
	})
	for _, want := range []string{"agm schedule patch applied", "code=S7", "bot_id=agm1", "NEW_SPEC", "new_tz=Asia/Taipei"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q:\n%s", want, out)
		}
	}
}

func TestLogRestrictedPatchDeletedScheduleStillLogsRequested(t *testing.T) {
	before := &schedules.Schedule{ID: "s1", CodeNo: 7, TZ: "UTC", Enabled: 1, SpecJSON: agmSeedSpec}
	head := func(_ context.Context, _ string) (*schedules.Schedule, *apierr.Error) {
		return nil, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found"}}
	}
	tz := "Asia/Taipei"
	enabled := false
	in := schedules.PatchInput{TZ: &tz, Enabled: &enabled, Spec: &schedules.SpecIn{Mode: "daily", Holidays: strPtrForLog("skip")}}
	out := captureSlog(t, func() {
		logRestrictedPatch(context.Background(), head, auth.Principal{Kind: auth.Bot, BotID: "agm1"}, before, in)
	})
	for _, want := range []string{"agm schedule patch applied", "code=S7", "bot_id=agm1", "new_tz=Asia/Taipei", "new_enabled=false", "skip"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "打卡") && !strings.Contains(out, "08:55") {
		t.Fatalf("log must carry the old spec:\n%s", out)
	}
}

func strPtrForLog(s string) *string { return &s }
