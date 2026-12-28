package core

import (
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func TestWorkModeIsSetByTheUserOrThatProjectsManagerOnly(t *testing.T) {
	e := newCoreEnv(t)
	add := func(id, project, role, managedBy string) {
		e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role,managed_by) VALUES (?,?,?,'claude',?,'2026-01-01T00:00:00.000Z',?,?)",
			id, project, id, "tok-"+id, role, managedBy)
	}
	e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p9','/tmp/p9','p9','local','2026-01-01T00:00:00.000Z')")
	add("boss", "p1", "manager", "user")
	add("adv", "p1", "advisor", "user")
	add("kid", "p1", "manager", "child")
	add("other", "p9", "manager", "user")
	put := func(p auth.Principal) error {
		_, err := e.call(p, putWorkMode, http.MethodPut, "/api/projects/p1/work-mode", `{"work_mode":true}`)
		return err
	}
	for _, id := range []string{"adv", "kid", "other", "nobody"} {
		if put(asBot(id)) == nil {
			t.Fatal(id, "must be refused")
		}
	}
	if len(e.cfg.patches) != 0 {
		t.Fatal(e.cfg.patches)
	}
	for _, p := range []auth.Principal{user, asBot("boss")} {
		if err := put(p); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.cfg.patches) != 2 || e.cfg.patches[0].WorkMode == nil || !*e.cfg.patches[0].WorkMode {
		t.Fatal(e.cfg.patches)
	}
}
