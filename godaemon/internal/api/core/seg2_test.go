package core

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestStateIsTheUsersSnapshotOrTheCallersOwnView(t *testing.T) {
	e := newCoreEnv(t)
	out, err := e.call(user, getState, "GET", "/api/state", "")
	if err != nil {
		t.Fatal(err)
	}
	if keys, ok := out["host_baseline_orphan_sync_keys"].([]string); !ok || len(keys) != 0 {
		t.Fatalf("orphan keys must be an empty list, got %#v", out["host_baseline_orphan_sync_keys"])
	}
	if out["host_baseline_sync"].(map[string]any)["local"] != "ask" {
		t.Fatalf("sync = %v", out["host_baseline_sync"])
	}
	out, err = e.call(asBot("b-1"), getState, "GET", "/api/state", "")
	if err != nil || out["caller"] != "b-1" {
		t.Fatalf("a bot sees its own view: %v %v", out, err)
	}
	_, err = e.call(asService(), getState, "GET", "/api/state", "")
	wantLc(t, err, ports.LcForbidden, "user_only")
}

func TestCreatingAProjectCanonicalizesTheLocalPathAndDerivesTheLabel(t *testing.T) {
	e := newCoreEnv(t)
	dir := t.TempDir()
	out, err := e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`/","host":"  "}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.cfg.created) != 1 {
		t.Fatalf("created = %v", e.cfg.created)
	}
	c := e.cfg.created[0]
	want, _ := canonicalPath(dir)
	if c.Host != "local" || c.Path != want || c.Label != defaultLabel(want) || out["project_id"] != c.ID {
		t.Fatalf("created %+v out %v", c, out)
	}
	if e.emits.kinds()[0] != "project_changed" {
		t.Fatal(e.emits.kinds())
	}
}

func TestCreatingAProjectRefusesBadInputBeforeWriting(t *testing.T) {
	e := newCoreEnv(t)
	dir := t.TempDir()
	for _, c := range []struct{ body, msg string }{
		{`{"path":"relative/x"}`, "project path must be absolute (or start with ~/)"},
		{`{"path":"` + dir + `/missing"}`, "project path does not exist: " + dir + "/missing"},
		{`{"path":"` + dir + `","label":"a\nb"}`, "project label must not contain control or invisible characters"},
	} {
		_, err := e.call(user, postProject, "POST", "/api/projects", c.body)
		lc := wantLc(t, err, ports.LcBad, "")
		if lc.Message != c.msg {
			t.Errorf("%s: %q", c.body, lc.Message)
		}
	}
	if len(e.cfg.created) != 0 {
		t.Fatal("nothing may be written")
	}
	_, err := e.call(user, postProject, "POST", "/api/projects", `{"path":"/x","host":"far"}`)
	wantLc(t, err, ports.LcUnavailable, "not_wired")
}

func TestADuplicateProjectAndAProjectionRefusalAreConflicts(t *testing.T) {
	e := newCoreEnv(t)
	dir := t.TempDir()
	e.cfg.err = ErrDuplicateProject
	_, err := e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`"}`)
	lc := wantLc(t, err, ports.LcConflict, "project path already registered")
	if lc.Body["path"] == nil {
		t.Fatal(lc.Body)
	}
	e.cfg.err = &ProjectionRefused{Detail: "3 bots would vanish", Bots: []string{"b1"}}
	_, err = e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`"}`)
	lc = wantLc(t, err, ports.LcConflict, "projection_refused")
	if lc.Body["config_written"] != false || !strings.HasPrefix(lc.Body["message"].(string), "3 bots would vanish（") {
		t.Fatal(lc.Body)
	}
	e.cfg.err = config.ErrConfigChangedOnDisk
	_, err = e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`"}`)
	wantLc(t, err, ports.LcConflict, "config_changed_on_disk")
	e.cfg.err = &ConfigInvalid{Message: "bad toml"}
	_, err = e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`"}`)
	lc = wantLc(t, err, ports.LcBadValue, "")
	if lc.Body["error"] != "config_invalid" {
		t.Fatal(lc.Body)
	}
	e.cfg.err = errors.New("disk on fire")
	_, err = e.call(user, postProject, "POST", "/api/projects", `{"path":"`+dir+`"}`)
	wantLc(t, err, ports.LcUpstream, "")
}

func TestPatchRenamesTheProjectAndRejectsABlankLabel(t *testing.T) {
	e := newCoreEnv(t)
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"label":"  改過的名字  "}`); err != nil {
		t.Fatal(err)
	}
	if got := *e.cfg.patches[0].Label; got != "改過的名字" {
		t.Fatalf("the label is trimmed: %q", got)
	}
	_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"label":"   "}`)
	wantLc(t, err, ports.LcBad, "")
	e.cfg.err = ErrNoProject
	_, err = e.call(user, patchProject, "PATCH", "/api/projects/nope", `{"label":"x"}`)
	wantLc(t, err, ports.LcNotFound, "")
}

func TestPatchHandsAProjectOffAndNullClearsIt(t *testing.T) {
	e := newCoreEnv(t)
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"handed_off_to":" agm-host "}`); err != nil {
		t.Fatal(err)
	}
	if h := e.cfg.patches[0].HandedOffTo; h == nil || *h == nil || **h != "agm-host" {
		t.Fatalf("handoff = %v", h)
	}
	for _, body := range []string{`{"handed_off_to":""}`, `{"handed_off_to":"  "}`, `{"handed_off_to":3}`} {
		_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", body)
		wantLc(t, err, ports.LcBad, "")
	}
	if len(e.cfg.patches) != 1 {
		t.Fatal("invalid handoff was written")
	}
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"handed_off_to":null,"role_policy":null}`); err != nil {
		t.Fatal(err)
	}
	last := e.cfg.patches[len(e.cfg.patches)-1]
	if last.HandedOffTo == nil || *last.HandedOffTo != nil || last.RolePolicy == nil || len(*last.RolePolicy) != 0 {
		t.Fatalf("null must clear both fields: %+v", last)
	}
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{}`); err != nil {
		t.Fatal(err)
	}
	last = e.cfg.patches[len(e.cfg.patches)-1]
	if last.HandedOffTo != nil || last.RolePolicy != nil {
		t.Fatalf("omitted fields changed: %+v", last)
	}
}

func TestOnlyTheUserSetsModeManagerPolicyDeputyOrDispatch(t *testing.T) {
	e := newCoreEnv(t)
	agm := e.agm()
	for _, body := range []string{`{"mode":"expert"}`, `{"manager_bot_id":"x"}`, `{"role_policy":{}}`, `{"role_policy":null}`, `{"deputy":null}`, `{"specialist_dispatch":false}`} {
		_, err := e.call(asBot(agm), patchProject, "PATCH", "/api/projects/p1", body)
		wantLc(t, err, ports.LcForbidden, "user_only")
	}
	e.bot("b-plain", "plain", "t")
	_, err := e.call(asBot("b-plain"), patchProject, "PATCH", "/api/projects/p1", `{"label":"x"}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
	_, err = e.call(asBot("b-plain"), patchProject, "PATCH", "/api/projects/p1", `{"handed_off_to":null}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
	if _, err := e.call(asBot(agm), patchProject, "PATCH", "/api/projects/p1", `{"label":"x"}`); err != nil {
		t.Fatalf("an AGM role may rename: %v", err)
	}
	if len(e.cfg.patches) != 1 {
		t.Fatal(e.cfg.patches)
	}
}

func TestRolePolicyIsValidatedPerRole(t *testing.T) {
	e := newCoreEnv(t)
	for _, body := range []string{`{"role_policy":1}`, `{"role_policy":[]}`, `{"role_policy":true}`} {
		_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", body)
		wantLc(t, err, ports.LcBadValue, "invalid_role_policy")
	}
	if len(e.cfg.patches) != 0 {
		t.Fatal("invalid policy was written")
	}
	_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"role_policy":{"boss":{}}}`)
	lc := wantLc(t, err, ports.LcBadValue, "invalid_role_policy")
	if lc.Body["role"] != "boss" {
		t.Fatal(lc.Body)
	}
	_, err = e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"role_policy":"x"}`)
	wantLc(t, err, ports.LcBadValue, "invalid_role_policy")
	_, err = e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"role_policy":{"advisor":{"keep_warm_after_min":99}}}`)
	wantLc(t, err, ports.LcBadValue, "invalid_runtime_policy")
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"role_policy":{"manager":{"keep_warm_after_min":30}}}`); err != nil {
		t.Fatal(err)
	}
	if rp := e.cfg.patches[0].RolePolicy; rp == nil || *(*rp)["manager"].KeepWarmAfterMin != 30 {
		t.Fatalf("%v", rp)
	}
	for _, body := range []string{`{"role_policy":null}`, `{"role_policy":{}}`} {
		if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", body); err != nil {
			t.Fatal(err)
		}
		rp := e.cfg.patches[len(e.cfg.patches)-1].RolePolicy
		if rp == nil || len(*rp) != 0 {
			t.Fatalf("policy not cleared: %v", rp)
		}
	}
}

func TestDeputyIsParsedValidatedAndClearable(t *testing.T) {
	e := newCoreEnv(t)
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"deputy":{"bot_id":" b9 ","after_sec":120}}`); err != nil {
		t.Fatal(err)
	}
	if len(e.deputy.got) != 1 || e.deputy.got[0].BotID != "b9" || e.deputy.got[0].AfterSec != 120 {
		t.Fatalf("validated %v", e.deputy.got)
	}
	_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"deputy":{"bot_id":"b9","after_sec":10}}`)
	wantLc(t, err, ports.LcBadValue, "deputy_after_sec_too_small")
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"deputy":null}`); err != nil {
		t.Fatal(err)
	}
	if d := e.cfg.patches[1].Deputy; d == nil || *d != nil {
		t.Fatalf("null clears the deputy: %v", d)
	}
}

func TestModeChangesWithdrawSpecialistsAndReportRunningBots(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("b-run", "runner", "t")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r1','b-run','running','idle',?)", db.Now())
	out, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"mode":"expert"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["needs_restart"] != true || len(e.hooks.withdrawn) != 1 {
		t.Fatalf("out %v withdrawn %v", out, e.hooks.withdrawn)
	}
	out, _ = e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"label":"y"}`)
	if out["needs_restart"] != false {
		t.Fatal(out)
	}
	_, err = e.call(user, patchProject, "PATCH", "/api/projects/nope", `{"mode":"expert"}`)
	wantLc(t, err, ports.LcNotFound, "")
}

func TestARelocationWhoseDBRewriteFailsPutsTheOldPathBack(t *testing.T) {
	e := newCoreEnv(t)
	e.reloc.rewrite = errors.New("db locked")
	_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
	lc := wantLc(t, err, ports.LcUpstream, "")
	if lc.Message != "db locked" || len(e.cfg.restored) != 1 || e.reloc.released != 1 {
		t.Fatalf("msg %q restored %v released %d", lc.Message, e.cfg.restored, e.reloc.released)
	}
	if e.reloc.begun != 1 || len(e.cfg.patches) != 1 || e.cfg.patches[0].Relocate.Intent != "intent-1" || len(e.reloc.abandoned) != 1 || e.reloc.abandoned[0] != "intent-1" {
		t.Fatalf("journal begun %d patches %+v abandoned %v", e.reloc.begun, e.cfg.patches, e.reloc.abandoned)
	}
	e.reloc.rewrite = nil
	out, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
	if err != nil || out["path"] != "/tmp" {
		t.Fatalf("the response reads the path back from the DB: %v %v", out, err)
	}
	e.reloc.authErr = forbidden("user_only")
	_, err = e.call(asBot("x"), patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
}

var seg2Routes = []struct{ method, path, body string }{
	{http.MethodPost, "/api/projects", `{"path":"/tmp"}`},
	{http.MethodPatch, "/api/projects/p1", `{"label":"x"}`},
}

func TestAPlainBotIsRefusedOnProjectWrites(t *testing.T) {
	e, up := routedEnv(t)
	e.bot("b-plain", "plain", "plain-tok")
	for _, c := range seg2Routes {
		w := send(c.method, c.path, c.body, botHeaders("b-plain", "plain-tok"))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if w := send(http.MethodGet, "/api/state", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous state = %d", w.Code)
	}
	if len(up.Seen()) != 0 {
		t.Fatalf("reached Rust %d times", len(up.Seen()))
	}
}

func TestTheUserReachesTheGoHandlersAndAnUnconfiguredRuntimeIsUnhandled(t *testing.T) {
	_, up := routedEnv(t)
	w := send(http.MethodGet, "/api/state", "", userHeaders())
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"host_baseline_sync":{"local":"ask"}`) {
		t.Fatalf("state = %d %s", w.Code, w.Body)
	}
	w = send(http.MethodPatch, "/api/projects/p1", `{"label":`, userHeaders())
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON = %d %s", w.Code, w.Body)
	}
	reset()
	w = send(http.MethodGet, "/api/state", "", userHeaders())
	if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"not_handled_in_go","method":"GET","path":"/api/state"}` || len(up.Seen()) != 1 {
		t.Fatalf("an unconfigured runtime leaves the request unhandled: %d %s %v", w.Code, w.Body, up.Seen())
	}
}
