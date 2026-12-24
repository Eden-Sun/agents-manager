package main

import (
	"net/http"
	"strings"
	"testing"

	apiledger "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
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
	unhandled := depstest.Live(t, deps.Deps{DB: conn, UIToken: auth.Fixed(coreRouteToken)})
	h := routes.Handler(http.NotFoundHandler())
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	live := w7JSON(t, w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""), http.StatusOK)
	items, ok := live["items"].([]any)
	if !ok || len(items) != 1 || len(unhandled.Seen()) != 0 {
		t.Fatalf("live items = %v, forwards = %d", live, len(unhandled.Seen()))
	}
	if _, present := items[0].(map[string]any)["deploy_state"]; present {
		t.Fatalf("unrelated repo gained a deploy state: %v", items)
	}
	c.rt.Mode = ports.ModeReplay
	c.rt.HostExec = portstest.NewFakeHostExecPort(log)
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	if got := w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""); got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), `"reason":"live_not_wired"`) || len(unhandled.Seen()) != 0 {
		t.Fatalf("replay-mode runtime status = %d %s, unhandled %v", got.Code, got.Body, unhandled.Seen())
	}
	if got := log.Snapshot(); len(got) != 0 {
		t.Fatalf("unexpected git commands: %+v", got)
	}
}
