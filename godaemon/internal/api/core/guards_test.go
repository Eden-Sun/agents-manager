package core

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRuntimeOverrideAndEnvMergeNeedAFleetOperator(t *testing.T) {
	for _, body := range []string{`{"runtime_override":{"keep_warm":false}}`, `{"env_merge":{"CLAUDE_CODE_MAX_OUTPUT_TOKENS":"9"}}`} {
		e := newCoreEnv(t)
		e.userBot("b1", "target")
		e.bot("op", "operator", "t")
		_, err := e.patchAs(asBot("op"), "b1", body)
		wantLc(t, err, ports.LcForbidden, "user_only")
		if len(e.cfg.botPatches) != 0 {
			t.Fatalf("%s: refused before writing: %v", body, e.cfg.botPatches)
		}
		e.patch.fleet["op"] = true
		if _, err := e.patchAs(asBot("op"), "b1", body); err != nil {
			t.Fatalf("%s: a fleet operator may: %v", body, err)
		}
		if len(e.cfg.botPatches) != 1 {
			t.Fatalf("%s: %v", body, e.cfg.botPatches)
		}
	}
}

func TestEachAGMTunableFieldNeedsARoleAndTheCallersOwnTree(t *testing.T) {
	for _, body := range []string{`{"args":["-x"]}`, `{"autostart":true}`, `{"inject_hooks":true}`, `{"auto_approve":true}`, `{"primary":true}`, `{"persona":"x"}`} {
		e := newCoreEnv(t)
		e.userBot("b1", "target")
		e.bot("plain", "plain", "t")
		e.childBot("pk", "plain")
		_, err := e.patchAs(asBot("plain"), "pk", body)
		wantLc(t, err, ports.LcForbidden, "user_only")
		agm := e.agm()
		_, err = e.patchAs(asBot(agm), "b1", body)
		wantLc(t, err, ports.LcForbidden, "user_only")
		if len(e.cfg.botPatches) != 0 || *e.col("pk", "is_primary") != "0" || *e.col("b1", "is_primary") != "0" {
			t.Fatalf("%s: nothing written before the refusals", body)
		}
		e.childBot("k1", agm)
		if _, err := e.patchAs(asBot(agm), "k1", body); err != nil {
			t.Fatalf("%s: an AGM role may tune its own child: %v", body, err)
		}
	}
}

func TestAProjectDeleteStopsAtItsGuard(t *testing.T) {
	e := newCoreEnv(t)
	e.del.guardErr = conflict("supervisor_owned", map[string]any{"project_id": "p1"})
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcConflict, "supervisor_owned")
	if len(e.cfg.deleted) != 0 {
		t.Fatalf("guarded: %v", e.cfg.deleted)
	}
	e.del.guardErr = nil
	if _, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); err != nil {
		t.Fatal(err)
	}
	if len(e.cfg.deleted) != 1 {
		t.Fatalf("unguarded: %v", e.cfg.deleted)
	}
}

func TestRelocationIsAuthorizedForTheCallingBot(t *testing.T) {
	e := newCoreEnv(t)
	agm := e.agm()
	if _, err := e.call(asBot(agm), patchProject, "PATCH", "/api/projects/p1", `{"path":"/new"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"path":"/new2"}`); err != nil {
		t.Fatal(err)
	}
	if c := e.reloc.callers; len(c) != 2 || c[0] == nil || *c[0] != agm || c[1] != nil {
		t.Fatalf("callers %v", c)
	}
}

func TestOnlyAnAGMRoleBotHandsAProjectOff(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("b-plain", "plain", "t")
	_, err := e.call(asBot("b-plain"), patchProject, "PATCH", "/api/projects/p1", `{"handed_off_to":"agm-host"}`)
	wantLc(t, err, ports.LcForbidden, "user_only")
	if len(e.cfg.patches) != 0 {
		t.Fatal(e.cfg.patches)
	}
	agm := e.agm()
	if _, err := e.call(asBot(agm), patchProject, "PATCH", "/api/projects/p1", `{"handed_off_to":"agm-host"}`); err != nil {
		t.Fatal(err)
	}
	if len(e.cfg.patches) != 1 {
		t.Fatal(e.cfg.patches)
	}
}

func TestAForkSessionMustBePlainBeforeItReachesTheCLI(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, sess := range []string{"a b", "x;rm", "s/../t", "$(id)", strings.Repeat("a", 129)} {
		_, err := resumeOpts(startQuery{resume: s("fork"), session: s(sess)})
		if lc := wantLc(t, err, ports.LcBad, ""); lc.Message != "`session` must be a plain session id" {
			t.Fatalf("%q: %q", sess, lc.Message)
		}
	}
	e := newCoreEnv(t)
	f := e.lifecycle()
	e.userBot("b1", "alfa")
	_, err := e.call(user, startBotRoute, "POST", "/api/bots/b1/start?resume=fork&session=a%20b", "")
	wantLc(t, err, ports.LcBad, "")
	if len(f.started) != 0 {
		t.Fatalf("never started: %v", f.started)
	}
}
