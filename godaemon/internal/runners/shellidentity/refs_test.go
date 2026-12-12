//go:build unix

package shellidentity

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (r *remote) ref(host string) string {
	r.t.Helper()
	got, err := r.svc.firstReference(r.ctx, host, "cc0")
	if err != nil {
		r.t.Fatal(err)
	}
	if got == nil {
		return ""
	}
	return got.Type + ":" + got.ID
}

func TestReferenceLookupScopesBareBotsKindAndSupervisorRolesToTheirHost(t *testing.T) {
	r := newRemote(t, nil)
	now := db.Now()
	r.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p-local','/tmp/local','local','local',?)", now)
	r.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('bare','p-local','bare-default','claude','t1',?)", now)
	if r.ref("local") != "" {
		t.Fatal("bare Claude Bot shares credentials but does not explicitly reference cc0")
	}
	r.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES ('other','p-local','codex-reference','codex','cc0','t2',?)", now)
	if r.ref("local") != "" {
		t.Fatal("non-Claude identity names do not refer to ccN")
	}
	r.addClaudeRef("remote-cc0")
	if r.ref("local") != "" || r.ref(r.host) != "bot:remote-cc0" {
		t.Fatal("a matching Bot on another host does not block local deletion")
	}
	r.exec("UPDATE bots SET deleted_at=? WHERE id='remote-cc0'", now)
	if r.ref(r.host) != "" {
		t.Fatal("a deleted Bot is not a reference")
	}
	r.exec("UPDATE bots SET deleted_at=NULL, identity=NULL WHERE id='remote-cc0'")
	r.exec("INSERT INTO supervisors (id, project_id, identity, created_at, updated_at) VALUES ('remote-patrol', ?, 'cc0', ?, ?)", r.project, now, now)
	if r.ref("local") != "" || r.ref(r.host) != "supervisor:remote-patrol" {
		t.Fatal("supervisor.project_id prevents a remote patrol identity from blocking local removal")
	}
	r.exec("UPDATE supervisors SET identity='cc1' WHERE id='remote-patrol'")
	r.exec("INSERT INTO supervisor_roles (role, bot_id, identity, created_at, updated_at) VALUES ('responder', 'remote-cc0', 'cc0', ?, ?)", now, now)
	if r.ref("local") != "" || r.ref(r.host) != "supervisor_role:responder" {
		t.Fatal("role.bot_id derives the host from the linked Bot's project")
	}
}

func TestPatrolSupervisorAndRuntimeReferencesReportTheirOwnIds(t *testing.T) {
	r := newRemote(t, nil)
	now := db.Now()
	r.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('patrol',?,'patrol-agent','claude','t1',?)", r.project, now)
	r.exec("INSERT INTO supervisors (id, bot_id, project_id, identity, created_at, updated_at) VALUES ('AGM', 'patrol', ?, 'cc0', ?, ?)", r.project, now, now)
	if r.ref(r.host) != "supervisor:AGM" {
		t.Fatal("patrol is persisted on supervisors, not supervisor_roles")
	}
	r.exec("UPDATE supervisors SET identity='cc1' WHERE id='AGM'")
	r.exec("INSERT INTO runs (id, bot_id, state, agent_status, runtime_identity, started_at) VALUES ('run-old','patrol','exited','idle','cc0',?)", "2026-01-01T00:00:00Z")
	if r.ref(r.host) != "" {
		t.Fatal("a finished run is not a reference")
	}
	r.exec("INSERT INTO runs (id, bot_id, state, agent_status, runtime_identity, started_at) VALUES ('run-1','patrol','running','idle','cc0',?)", now)
	if r.ref(r.host) != "runtime:run-1" {
		t.Fatal("runtime references report the run id, not its Bot id")
	}
	if _, body, status := r.delete(); status != 409 || body["reason"] != "identity_in_use" || r.workerCalls.Load() != 0 {
		t.Fatalf("%v", body)
	}
}
