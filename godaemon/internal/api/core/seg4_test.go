package core

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *coreEnv) add(body string) (map[string]any, error) {
	return e.call(user, postBot, "POST", "/api/projects/p1/bots", body)
}

func TestCreateSQLMatchesRustVerbatim(t *testing.T) {
	if liveBotNamesSQL != "SELECT name FROM bots WHERE project_id = ? AND deleted_at IS NULL" {
		t.Fatal("liveBotNamesSQL drifted")
	}
}

func TestNextFreeNameBumpsTheSuffixOnCharBoundaries(t *testing.T) {
	taken := func(n string) bool { return n == "cc1-1" || n == "cc1-2" || n == "review" }
	for wanted, want := range map[string]string{"cc1-1": "cc1-3", "cc1-9": "cc1-3", "review": "review-1"} {
		if got := nextFreeName(wanted, taken); got != want {
			t.Errorf("%s → %s, want %s", wanted, got, want)
		}
	}
	if got := nextFreeName(strings.Repeat("a", 32), taken); len(got) > 32 {
		t.Fatal(got)
	}
	long := strings.Repeat("審", 40)
	if got := nextFreeName(long, func(n string) bool { return n == long }); got != strings.Repeat("審", 30)+"-1" {
		t.Fatal(got)
	}
	name := strings.Repeat("a", 29) + "中"
	if got := nextFreeName(name, func(n string) bool { return n == name }); got == name || len([]rune(got)) > 32 {
		t.Fatal(got)
	}
}

func TestBotCreateRefusesFlagLikeModelsReservedEnvAndControlCharacters(t *testing.T) {
	e := newCoreEnv(t)
	for _, body := range []string{
		`{"name":"m1","kind":"claude","model":"--dangerously-skip-permissions"}`,
		`{"name":"m2","kind":"codex","model":"-c"}`,
		`{"name":"m3","kind":"claude","model":"opus extra"}`,
		`{"name":"e1","kind":"claude","env":{"AM_BOT_TOKEN":"x"}}`,
		`{"name":"e2","kind":"claude","env":{"BAD-NAME":"x"}}`,
		`{"name":"e3","kind":"claude","env":{"OK":"a\nb"}}`,
		`{"name":"n1\u001b[31m","kind":"claude"}`,
		`{"name":"n2\u202ex","kind":"claude"}`,
		`{"name":"a1","kind":"claude","args":["x\u0000y"]}`,
		`{"name":"k1","kind":"gemini"}`,
		`{"name":"r1","kind":"claude","role":"manager"}`,
	} {
		_, err := e.add(body)
		wantLc(t, err, ports.LcBad, "")
	}
	for _, bad := range []string{"CLAUDE CONFIG DIR", "9LIVES", "A-B", "", "A=B"} {
		_, err := e.add(`{"name":"ebad","kind":"claude","env":{"` + bad + `":"1"}}`)
		if lc := wantLc(t, err, ports.LcBad, ""); !strings.Contains(lc.Message, "`"+bad+"`") {
			t.Errorf("%q must be named: %s", bad, lc.Message)
		}
	}
	if len(e.cfg.bots) != 0 {
		t.Fatal("refused requests leave nothing")
	}
	out, err := e.add(`{"name":"ok","kind":"claude"}`)
	if err != nil || out["name"] != "ok" || e.emits.kinds()[0] != "bot_changed" {
		t.Fatalf("%v %v", out, err)
	}
	b := e.cfg.bots[0]
	if !b.InjectHooks || !b.AutoApprove || b.Role != nil || len(b.Args) != 0 || b.Args == nil {
		t.Fatalf("defaults %+v", b)
	}
}

func TestDeprecatedModelsAreRemappedAtCreateAndTheResponseSaysSo(t *testing.T) {
	e := newCoreEnv(t)
	out, err := e.add(`{"name":"old-codex","kind":"codex","model":"gpt-5.6-luna"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := out["remapped"].(map[string]any)["model"].(map[string]any)
	if m["from"] != "gpt-5.6-luna" || m["to"] != "gpt-6-luna" || *e.cfg.bots[0].Model != "gpt-6-luna" {
		t.Fatal(out)
	}
	out, _ = e.add(`{"name":"old-claude","kind":"claude","model":"opus"}`)
	if out["remapped"].(map[string]any)["model"].(map[string]any)["to"] != "claude-opus-5-5" {
		t.Fatal(out)
	}
	out, _ = e.add(`{"name":"exact","kind":"claude","model":"claude-opus-4-1"}`)
	if _, has := out["remapped"]; has {
		t.Fatal(out)
	}
}

func TestOpenAIAPIBotIsCreatedOnlyWhenConfiguredAndWithItsOwnModels(t *testing.T) {
	e := newCoreEnv(t)
	_, err := e.add(`{"name":"oa","kind":"openai-api"}`)
	lc := wantLc(t, err, ports.LcConflict, "openai_not_configured")
	if lc.Body["message"] != "OpenAI 未啟用或未設定金鑰" {
		t.Fatal(lc.Body)
	}
	e.create.openAIOK = true
	if _, err := e.add(`{"name":"oa","kind":"openai-api"}`); err != nil {
		t.Fatal(err)
	}
	if b := e.cfg.bots[0]; *b.Model != "gpt-6.2-astra" || *b.Effort != "medium" {
		t.Fatalf("defaults %v %v", *b.Model, *b.Effort)
	}
	for body, reason := range map[string]string{
		`{"name":"x1","kind":"openai-api","model":"claude-opus-5-5"}`:             "api_bot_model_unsupported",
		`{"name":"x2","kind":"openai-api","model":"gpt-4"}`:                       "api_bot_model_unsupported",
		`{"name":"x3","kind":"openai-api","identity":"cc1"}`:                      "api_bot_cli_fields_unsupported",
		`{"name":"x4","kind":"openai-api","fast":true}`:                           "api_bot_cli_fields_unsupported",
		`{"name":"x5","kind":"claude-api","model":"gpt-6-luna"}`:                  "api_bot_model_unsupported",
		`{"name":"x6","kind":"openai-api","effort":"none"}`:                       "api_bot_effort_unsupported_for_model",
		`{"name":"x7","kind":"openai-api","model":"gpt-6.2-sol","effort":"none"}`: "api_bot_effort_unsupported_for_model",
	} {
		_, err := e.add(body)
		wantLc(t, err, ports.LcBadValue, reason)
	}
	if _, err := e.add(`{"name":"x8","kind":"openai-api","model":"gpt-6-luna","effort":"none"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.add(`{"name":"ca","kind":"claude-api"}`); err != nil || *e.cfg.bots[2].Model != "claude-opus-5-6" || *e.cfg.bots[2].Effort != "high" {
		t.Fatal(err)
	}
	for _, body := range []string{`{"name":"f1","kind":"claude-api","fast":true}`, `{"name":"f2","kind":"claude-api","model":"claude-opus-5-6","fast":true}`} {
		_, err := e.add(body)
		wantLc(t, err, ports.LcBadValue, "api_bot_fast_unsupported_for_model")
	}
	if _, err := e.add(`{"name":"f3","kind":"claude-api","model":"claude-opus-5-5","fast":true}`); err != nil || !e.cfg.bots[3].Fast {
		t.Fatal(err)
	}
}

func TestNamesIdentitiesAndRolesFollowTheProject(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("b-x", "taken", "t")
	_, err := e.add(`{"name":"taken","kind":"claude"}`)
	wantLc(t, err, ports.LcConflict, "bot name already in use")
	out, err := e.add(`{"name":"taken","name_auto":true,"kind":"claude"}`)
	if err != nil || out["name"] != "taken-1" {
		t.Fatalf("%v %v", out, err)
	}
	_, err = e.add(`{"name":"i1","kind":"claude","identity":"nope"}`)
	wantLc(t, err, ports.LcNotFound, "")
	_, err = e.add(`{"name":"i2","kind":"codex","identity":"cc1"}`)
	if lc := wantLc(t, err, ports.LcBad, ""); lc.Message != "identity `cc1` is for claude but this bot is codex" {
		t.Fatal(lc.Message)
	}
	e.create.disabled = map[string]bool{"local/grok": true}
	_, err = e.add(`{"name":"g","kind":"grok"}`)
	wantLc(t, err, ports.LcConflict, "kind_disabled")
	e.exec("UPDATE projects SET mode='expert' WHERE id='p1'")
	if _, err := e.add(`{"name":"ex","kind":"claude"}`); err != nil || *e.cfg.bots[len(e.cfg.bots)-1].Role != "executor" {
		t.Fatalf("an expert project defaults to executor: %v", err)
	}
	if _, err := e.add(`{"name":"adv","kind":"claude","role":"advisor"}`); err != nil {
		t.Fatal(err)
	}
	e.cfg.err = ErrNoProject
	_, err = e.add(`{"name":"z","kind":"claude"}`)
	wantLc(t, err, ports.LcNotFound, "")
}

func TestAClientRequestIDReplaysTheSameRequestAndRefusesADifferentOne(t *testing.T) {
	e := newCoreEnv(t)
	body := `{"name":"cc1-1","name_auto":true,"kind":"claude","client_request_id":"req-1"}`
	first, err := e.add(body)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.add(body)
	if err != nil || again["replayed"] != true || again["bot_id"] != first["bot_id"] {
		t.Fatalf("%v %v", again, err)
	}
	_, err = e.add(`{"name":"cc1-1","name_auto":true,"kind":"codex","client_request_id":"req-1"}`)
	lc := wantLc(t, err, ports.LcConflict, "request_id_reused")
	if lc.Body["bot_id"] != first["bot_id"] {
		t.Fatal(lc.Body)
	}
	for _, bad := range []string{`"a b"`, `"agm-role-setup:x"`, `"` + strings.Repeat("x", 129) + `"`} {
		_, err := e.add(`{"name":"q","kind":"claude","client_request_id":` + bad + `}`)
		wantLc(t, err, ports.LcBad, "")
	}
	want := `["p1",null,true,"claude",null,null,false,null,[],false,true,true,null,{},false,null,null,null]`
	if fp := *e.cfg.bots[0].CreateFingerprint; fp != want {
		t.Fatalf("the fingerprint must match serde_json's array:\n got %s\nwant %s", fp, want)
	}
}

func TestShareProfilesReserveAFolderAndGuardTheirFields(t *testing.T) {
	e := newCoreEnv(t)
	_, err := e.add(`{"name":"s1","kind":"claude","share_profile":"trusted"}`)
	wantLc(t, err, ports.LcBadValue, "confirm_trusted_required")
	_, err = e.add(`{"name":"s2","kind":"codex","share_profile":"restricted"}`)
	wantLc(t, err, ports.LcConflict, "unsupported_kind")
	_, err = e.add(`{"name":"s3","kind":"claude","share_profile":"restricted","args":["--x"]}`)
	wantLc(t, err, ports.LcBadValue, "restricted_no_custom")
	_, err = e.add(`{"name":"s4","kind":"claude","share_folder":{"kind":"new","name":"x"}}`)
	wantLc(t, err, ports.LcBad, "")
	_, err = e.add(`{"name":"s5","kind":"claude","confirm_trusted":true}`)
	wantLc(t, err, ports.LcBad, "")
	_, err = e.add(`{"name":"s6","kind":"claude","share_profile":"trusted","confirm_trusted":true,"share_folder":{"kind":"new","name":"x"}}`)
	wantLc(t, err, ports.LcBad, "")
	_, err = e.call(user, postBot, "POST", "/api/projects/p1/bots", `{"name":"s7","kind":"claude","share_folder":{"kind":"odd"}}`)
	if br, ok := err.(*bodyRejection); !ok || br.status != 422 {
		t.Fatalf("%T %v", err, err)
	}
	if _, err := e.add(`{"name":"r1","kind":"claude","share_profile":"restricted"}`); err != nil {
		t.Fatal(err)
	}
	b := e.cfg.bots[0]
	if *b.Model != "claude-opus-5-5" || b.AutoApprove || !b.InjectHooks || e.create.reserved[0] != "restricted:new:r1" || !e.create.finished[0] {
		t.Fatalf("%+v %v %v", b, e.create.reserved, e.create.finished)
	}
	if _, err := e.add(`{"name":"t1","kind":"claude","share_profile":"trusted","confirm_trusted":true}`); err != nil {
		t.Fatal(err)
	}
	if e.create.reserved[1] != "trusted:existing:/tmp" {
		t.Fatal(e.create.reserved)
	}
	e.cfg.err = ErrDuplicateName
	_, _ = e.add(`{"name":"r2","kind":"claude","share_profile":"restricted"}`)
	if e.create.finished[2] {
		t.Fatal("a failed create releases the reserved folder")
	}
}
