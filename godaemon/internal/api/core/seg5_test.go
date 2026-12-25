package core

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *coreEnv) patchAs(p auth.Principal, id, body string) (map[string]any, error) {
	return e.call(p, patchBotRoute, "PATCH", "/api/bots/"+id, body)
}

func (e *coreEnv) col(id, column string) *string {
	e.t.Helper()
	var v *string
	if err := e.conn.QueryRow("SELECT CAST("+column+" AS TEXT) FROM bots WHERE id=?", id).Scan(&v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func TestPatchSQLMatchesRustVerbatim(t *testing.T) {
	for name, drifted := range map[string]bool{
		"descends":            botDescendsSQL != "WITH RECURSIVE owned(id) AS (\n             SELECT id FROM bots WHERE id = ?\n             UNION\n             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id\n         )\n         SELECT EXISTS(SELECT 1 FROM owned WHERE id = ?)",
		"unprojected_primary": unprojectedPrimarySet != "primary_position = CASE WHEN primary_position = 0 THEN (SELECT COALESCE(MAX(primary_position), 0) + 1 FROM bots) ELSE primary_position END",
		"api_bot_session":     apiBotSessionSQL != "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL)",
		"unprojected_update":  unprojectedUpdateSQL != "UPDATE bots SET %s WHERE id = ? AND deleted_at IS NULL",
		"pin":                 pinSQL != "UPDATE bots SET is_primary = 1,\n           primary_position = CASE WHEN primary_position = 0\n             THEN (SELECT COALESCE(MAX(primary_position), 0) + 1 FROM bots) ELSE primary_position END\n         WHERE id = ? AND deleted_at IS NULL",
		"unpin":               unpinSQL != "UPDATE bots SET is_primary = 0 WHERE id = ? AND deleted_at IS NULL",
	} {
		if drifted {
			t.Errorf("%s drifted", name)
		}
	}
}

func TestBotPatchRefusesFlagLikeModelsReservedEnvAndControlCharacters(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "ok")
	for _, body := range []string{`{"model":"--model"}`, `{"env":{"AM_RUN_ID":"x"}}`, `{"env":{"PATH":"a\u0007"}}`, `{"name":"bell\u0007"}`,
		`{"args":["a\u0000"]}`, `{"env":{"BAD NAME":"1"}}`, `{"role":"boss"}`} {
		_, err := e.patchAs(user, "b1", body)
		wantLc(t, err, ports.LcBad, "")
	}
	if len(e.cfg.botPatches) != 0 {
		t.Fatal("nothing written")
	}
	if _, err := e.patchAs(user, "b1", `{"model":"","env":{"CLAUDE_CONFIG_DIR":"$HOME/.claude-x"}}`); err != nil {
		t.Fatal(err)
	}
	p := e.cfg.botPatches[0]
	if p.Model == nil || *p.Model != nil || (*p.Env)["CLAUDE_CONFIG_DIR"] != "$HOME/.claude-x" {
		t.Fatalf("an empty model clears it: %+v", p)
	}
	_, err := e.patchAs(user, "b1", `{"model":3}`)
	if br, ok := err.(*bodyRejection); !ok || br.status != http.StatusUnprocessableEntity {
		t.Fatalf("%T %v", err, err)
	}
}

func TestPatchKeepsTheClaudeOpusAliasAndAnExactVersion(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "c")
	out, err := e.patchAs(user, "b1", `{"model":"opus"}`)
	if err != nil {
		t.Fatalf("%v %v", out, err)
	}
	if _, has := out["remapped"]; has {
		t.Fatal(out)
	}
	if **e.cfg.botPatches[0].Model != "opus" {
		t.Fatalf("%v %v", out, err)
	}
	out, _ = e.patchAs(user, "b1", `{"model":"claude-opus-4-1"}`)
	if _, has := out["remapped"]; has {
		t.Fatal(out)
	}
}

func TestOpenAIAPIBotPatchFollowsPerModelEfforts(t *testing.T) {
	e := newCoreEnv(t)
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,model,effort,created_at) VALUES ('oa','p1','oa','openai-api','t','user','gpt-6-luna','none','2026-01-01T00:00:00.000Z')")
	_, err := e.patchAs(user, "oa", `{"model":"gpt-6.2-astra"}`)
	wantLc(t, err, ports.LcBadValue, "api_bot_effort_unsupported_for_model")
	_, err = e.patchAs(user, "oa", `{"model":"claude-opus-5-5"}`)
	wantLc(t, err, ports.LcBadValue, "api_bot_model_unsupported")
	if _, err := e.patchAs(user, "oa", `{"model":"gpt-6.2-astra","effort":"low"}`); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE bots SET model='gpt-6.2-astra', effort='low' WHERE id='oa'")
	out, err := e.patchAs(user, "oa", `{"model":null}`)
	if err != nil || **e.cfg.botPatches[1].Model != "gpt-6.2-astra" || out["needs_restart"] != false {
		t.Fatalf("null falls back to the kind's default model: %v %v", out, err)
	}
}

func TestOnlyTheUserOrAFleetOperatorTouchesEnvAndOnlyTheUserTouchesIdentityAndRole(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "target")
	e.exec("UPDATE bots SET env_json='{\"KEEP\":\"1\"}' WHERE id='b1'")
	e.bot("op", "operator", "t")
	_, err := e.patchAs(asBot("op"), "b1", `{"env":{}}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
	e.patch.fleet["op"] = true
	_, err = e.patchAs(asBot("op"), "b1", `{"env_merge":{"PATH":"/x","CLAUDE_CODE_MAX_OUTPUT_TOKENS":"9"}}`)
	lc := wantLc(t, err, ports.LcForbidden, "env_key_forbidden")
	if keys := lc.Body["keys"].([]string); len(keys) != 1 || keys[0] != "PATH" {
		t.Fatal(keys)
	}
	if _, err := e.patchAs(asBot("op"), "b1", `{"env_merge":{"KEEP":null,"CLAUDE_CODE_MAX_OUTPUT_TOKENS":"9"}}`); err != nil {
		t.Fatal(err)
	}
	if env := *e.cfg.botPatches[0].Env; len(env) != 1 || env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] != "9" {
		t.Fatalf("a removal is always allowed: %v", env)
	}
	_, err = e.patchAs(user, "b1", `{"env":{},"env_merge":{}}`)
	wantLc(t, err, ports.LcBad, "")
	for _, body := range []string{`{"identity":"cc1"}`, `{"role":"executor"}`, `{"manager_use":false}`, `{"track":"x"}`, `{"auto_low_priority":true}`} {
		_, err := e.patchAs(asBot("op"), "b1", body)
		wantLc(t, err, ports.LcForbidden, "user_only")
	}
	agm := e.agm()
	_, err = e.patchAs(asBot(agm), "b1", `{"persona":"x"}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
	e.childBot("k1", agm)
	if _, err := e.patchAs(asBot(agm), "k1", `{"persona":"x"}`); err != nil {
		t.Fatalf("an AGM role may tune its own child: %v", err)
	}
}

func TestRolesTracksAndNamesAreChecked(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.userBot("b2", "bravo")
	_, err := e.patchAs(user, "b1", `{"role":"specialist"}`)
	wantLc(t, err, ports.LcBadValue, "")
	if _, err := e.patchAs(user, "b1", `{"role":"specialist","track":" ui "}`); err != nil {
		t.Fatal(err)
	}
	if p := e.cfg.botPatches[0]; **p.Track != "ui" || **p.Role != "specialist" {
		t.Fatalf("%+v", p)
	}
	_, err = e.patchAs(user, "b1", `{"name":"bravo"}`)
	wantLc(t, err, ports.LcConflict, "bot name already in use in this project")
	e.cfg.err = ErrNoBot
	_, err = e.patchAs(user, "b1", `{"name":"charlie"}`)
	wantLc(t, err, ports.LcNotFound, "")
	_, err = e.patchAs(user, "nope", `{"model":"x"}`)
	wantLc(t, err, ports.LcNotFound, "")
}

func TestAChildBotIsPatchedInTheDBDirectly(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	out, err := e.patchAs(user, "k1", `{"model":" gpt-6-luna ","fast":true,"env":{"B":"2","A":"1"},"args":["-x"],"track":" ","runtime_override":{"keep_warm":false}}`)
	if err != nil || out["needs_restart"] != false {
		t.Fatalf("%v %v", out, err)
	}
	if *e.col("k1", "model") != "gpt-6-luna" || *e.col("k1", "fast") != "1" || *e.col("k1", "env_json") != `{"A":"1","B":"2"}` ||
		*e.col("k1", "args_json") != `["-x"]` || e.col("k1", "track") != nil || *e.col("k1", "runtime_override_json") != `{"keep_warm":false}` {
		t.Fatal("columns")
	}
	if len(e.cfg.botPatches) != 0 {
		t.Fatal("a child has no config entry")
	}
	_, err = e.patchAs(user, "k1", `{"role":"manager"}`)
	wantLc(t, err, ports.LcBad, "")
	_, err = e.patchAs(user, "k1", `{"auto_low_priority":true}`)
	wantLc(t, err, ports.LcBad, "")
	if _, err := e.patchAs(user, "k1", `{"primary":true}`); err != nil || *e.col("k1", "is_primary") != "1" {
		t.Fatal(err)
	}
}

func TestPrimaryIsDBOnlyAndNeverRidesAlongAConfigWrite(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	for _, body := range []string{`{"primary":true,"name":"x"}`, `{"primary":true,"manager_use":false}`, `{"primary":true,"auto_low_priority":true}`} {
		_, err := e.patchAs(user, "b1", body)
		wantLc(t, err, ports.LcBad, "")
		if *e.col("b1", "is_primary") != "0" || len(e.cfg.botPatches) != 0 {
			t.Fatalf("%s: a refused PATCH must leave both stores alone", body)
		}
	}
	out, err := e.patchAs(user, "b1", `{"primary":true}`)
	if err != nil || out["needs_restart"] != false || *e.col("b1", "is_primary") != "1" || *e.col("b1", "primary_position") == "0" || len(e.cfg.botPatches) != 0 {
		t.Fatalf("%v %v", out, err)
	}
}

func TestARunningBotGetsALiveApplyOrIsToldToRestart(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	e.patch.outcome = LiveOutcome{Kind: LiveApplied}
	out, err := e.patchAs(user, "b1", `{"model":"claude-opus-4-1"}`)
	if err != nil || out["needs_restart"] != false || e.patch.applied[0][0] != "model" {
		t.Fatalf("%v %v", out, err)
	}
	if la := out["live_apply"].(map[string]any); la["applied"] != true || la["reason"] != nil {
		t.Fatal(la)
	}
	e.patch.outcome = LiveOutcome{Kind: LiveFailed, Reason: "busy"}
	e.patch.deferOK = true
	out, _ = e.patchAs(user, "b1", `{"effort":"high"}`)
	if la := out["live_apply"].(map[string]any); la["deferred"] != true || out["needs_restart"] != false {
		t.Fatal(out)
	}
	e.patch.stale = true
	out, _ = e.patchAs(user, "b1", `{"persona":"p"}`)
	if out["needs_restart"] != true || out["live_apply"] != nil {
		t.Fatal(out)
	}
	e.patch.stampErr = errors.New("db locked")
	_, err = e.patchAs(user, "b1", `{"model":"x"}`)
	lc := wantLc(t, err, ports.LcUnavailable, "launch_revision_baseline_failed")
	if lc.Body["config_unchanged"] != true || lc.Body["retry_after_secs"] != 5 {
		t.Fatal(lc.Body)
	}
}

func TestRuntimeOverrideIsValidatedAndClearable(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	_, err := e.patchAs(user, "b1", `{"runtime_override":{"keep_warm_after_min":99}}`)
	wantLc(t, err, ports.LcBadValue, "invalid_runtime_policy")
	if _, err := e.patchAs(user, "b1", `{"runtime_override":null}`); err != nil {
		t.Fatal(err)
	}
	if ro := e.cfg.botPatches[0].RuntimeOverride; ro == nil || *ro != nil {
		t.Fatalf("null clears: %v", ro)
	}
}

func TestAPlainBotIsRefusedOnBotPatch(t *testing.T) {
	e, up := routedEnv(t)
	e.bot("b-plain", "plain", "plain-tok")
	e.userBot("b1", "alfa")
	if w := send(http.MethodPatch, "/api/bots/b1", `{"model":"x"}`, botHeaders("b-plain", "plain-tok")); w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(up.Seen()) != 0 {
		t.Fatal(len(up.Seen()))
	}
}

func TestLeavingSpecialistClearsTrackAndEmitsIncrementalBotChanged(t *testing.T) {
	e := newCoreEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p1'")
	e.userBot("b1", "alfa")
	e.userBot("b2", "bravo")
	e.exec("UPDATE bots SET role='specialist', track='infra' WHERE id='b1'")
	e.exec("UPDATE bots SET role='executor' WHERE id='b2'")

	if _, err := e.patchAs(user, "b1", `{"role":"executor"}`); err != nil {
		t.Fatal(err)
	}
	p := e.cfg.botPatches[len(e.cfg.botPatches)-1]
	if p.Role == nil || *p.Role == nil || **p.Role != "executor" {
		t.Fatalf("role patch = %+v", p.Role)
	}
	if p.Track == nil || *p.Track != nil {
		t.Fatalf("leaving specialist must clear track in config patch, got %+v", p.Track)
	}
	e.exec("UPDATE bots SET role='executor', track=NULL WHERE id='b1'")
	if _, err := e.patchAs(user, "b1", `{"model":"claude-sonnet-4-6"}`); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE bots SET model='claude-sonnet-4-6' WHERE id='b1'")
	e.exec("UPDATE bots SET role='specialist', track='ui' WHERE id='b1'")
	if _, err := e.patchAs(user, "b1", `{"role":"advisor"}`); err != nil {
		t.Fatal(err)
	}
	p2 := e.cfg.botPatches[len(e.cfg.botPatches)-1]
	if p2.Track == nil || *p2.Track != nil {
		t.Fatalf("specialist -> advisor must clear track, got %+v", p2.Track)
	}
	if _, err := e.patchAs(user, "b1", `{"role":null}`); err != nil {
		t.Fatal(err)
	}
	p3 := e.cfg.botPatches[len(e.cfg.botPatches)-1]
	if p3.Track == nil || *p3.Track != nil {
		t.Fatalf("specialist -> null must clear track, got %+v", p3.Track)
	}

	e.childBot("k1", "b1")
	e.exec("UPDATE bots SET role='specialist', track='db' WHERE id='k1'")
	e.views.botChanged = func(_ context.Context, id string) (map[string]any, bool) {
		patch := map[string]any{"role": nil, "track": nil}
		for _, col := range []string{"role", "track"} {
			if v := e.col(id, col); v != nil {
				patch[col] = *v
			}
		}
		return map[string]any{"bot_id": id, "patch": patch}, true
	}
	if _, err := e.patchAs(user, "k1", `{"role":"executor"}`); err != nil {
		t.Fatal(err)
	}
	if e.col("k1", "track") != nil {
		t.Fatalf("child leaving specialist kept track %q", *e.col("k1", "track"))
	}
	lastKind, lastData := e.emits.lastPayload()
	if lastKind != "bot_changed" || lastData["bot_id"] != "k1" {
		t.Fatalf("unexpected emit: %s %+v", lastKind, lastData)
	}
	patch, _ := lastData["patch"].(map[string]any)
	if patch["role"] != "executor" || patch["track"] != nil {
		t.Fatalf("bot_changed patch = %+v", patch)
	}
}

func TestClaudeAPIBotPatchRefusesFastOnOpus56(t *testing.T) {
	e := newCoreEnv(t)
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,model,effort,fast,created_at) VALUES ('ca','p1','ca','claude-api','t','user','claude-opus-5-6','high',0,'2026-01-01T00:00:00.000Z')")
	for _, body := range []string{`{"fast":true}`, `{"model":"claude-opus-5-6","fast":true}`} {
		_, err := e.patchAs(user, "ca", body)
		wantLc(t, err, ports.LcBadValue, "api_bot_fast_unsupported_for_model")
	}
	e.exec("UPDATE bots SET model='claude-opus-5-5', fast=1 WHERE id='ca'")
	for _, body := range []string{`{"model":"claude-opus-5-6"}`, `{"model":null}`} {
		_, err := e.patchAs(user, "ca", body)
		wantLc(t, err, ports.LcBadValue, "api_bot_fast_unsupported_for_model")
	}
	if len(e.cfg.botPatches) != 0 {
		t.Fatal("nothing written")
	}
	if _, err := e.patchAs(user, "ca", `{"model":"claude-opus-5-6","fast":false}`); err != nil {
		t.Fatal(err)
	}
}

func TestAModelPatchWhileTurboHoldsTheModelOnlySaves(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	e.patch.holdModel = true
	e.patch.outcome = LiveOutcome{Kind: LiveApplied}
	out, err := e.patchAs(user, "b1", `{"model":"claude-opus-4-1"}`)
	if err != nil || out["needs_restart"] != false || out["live_apply"] != nil || len(e.patch.applied) != 0 {
		t.Fatalf("%v %v %v", out, e.patch.applied, err)
	}
	if len(e.cfg.botPatches) != 1 {
		t.Fatalf("the model is still saved: %v", e.cfg.botPatches)
	}
	if _, err := e.patchAs(user, "b1", `{"effort":"high"}`); err != nil || len(e.patch.applied) != 1 || e.patch.applied[0][0] != "effort" {
		t.Fatalf("%v %v", e.patch.applied, err)
	}
}

func TestAVoiceCallBotCannotBeOpenedForDispatch(t *testing.T) {
	e := newCoreEnv(t)
	e.create.identities["voice"] = "claude"
	e.userBot("b1", "c")
	e.exec("UPDATE bots SET identity='voice' WHERE id='b1'")
	_, err := e.patchAs(user, "b1", `{"manager_use":true}`)
	wantLc(t, err, ports.LcConflict, "voice_identity_not_dispatchable")
	for _, body := range []string{`{"manager_use":false}`, `{"manager_use":true,"identity":null}`} {
		if _, err := e.patchAs(user, "b1", body); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
}
