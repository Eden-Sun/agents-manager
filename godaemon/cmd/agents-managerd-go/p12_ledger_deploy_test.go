package main

import (
	"net/http"
	"testing"

	apiledger "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type ledgerLiveExec struct{ *portstest.FakeHostExecPort }

func (ledgerLiveExec) PortMode() ports.Mode { return ports.ModeLive }

func TestLedgerDeployIsWiredOnlyForLiveCore(t *testing.T) {
	dir, conn := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/unrelated-project','fixture','t');
INSERT INTO ledger_items(id,project_id,code_no,ordinal,title,status,deploy_sha,created_at,updated_at)
VALUES('answer','p',1,0,'fixture','answered','123abcd','t','t');`)
	log := portstest.NewCallLog()
	c := &core{
		rt: ports.RuntimeSet{Mode: ports.ModeLive, LocalFS: portstest.NewFakeLocalFS(nil),
			HostExec: ledgerLiveExec{portstest.NewFakeHostExecPort(log)}, RuntimeMeta: portstest.NewFakeRuntimeMeta(dir)},
		hosts: hostsWiring{auth: hostauth.New(dir, hostauth.Hooks{})},
	}
	t.Cleanup(apiledger.ResetDeploy)
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "ledger")
	var forwards int
	deps.Configure(deps.Deps{DB: conn, UIToken: auth.Fixed(coreRouteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/projects/p/ledger":
			forwards++
			w.WriteHeader(http.StatusTeapot)
		default:
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
		}
	})})
	h := routes.Handler(http.NotFoundHandler())
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	live := w7JSON(t, w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""), http.StatusOK)
	items, ok := live["items"].([]any)
	if !ok || len(items) != 1 || forwards != 0 {
		t.Fatalf("live items = %v, forwards = %d", live, forwards)
	}
	if _, present := items[0].(map[string]any)["deploy_state"]; present {
		t.Fatalf("unrelated repo gained a deploy state: %v", items)
	}
	c.rt.Mode = ports.ModeReplay
	c.rt.HostExec = portstest.NewFakeHostExecPort(log)
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	if got := w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""); got.Code != http.StatusTeapot || forwards != 1 {
		t.Fatalf("shadow status = %d, forwards = %d", got.Code, forwards)
	}
	if got := log.Snapshot(); len(got) != 0 {
		t.Fatalf("unexpected git commands: %+v", got)
	}
}
