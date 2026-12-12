package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestWiredCodexHistorySkipsDisabledAndRefusesShadowSpawns(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	c.lcObs.roots.Identities = codexParityIdentities{}
	wireExec(t, c, `INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/tmp/p','p','local','2026-01-01');
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','codex','test-token','2026-01-01');`)
	bot := db.NewBot("b", "p", "b", "codex", "test-token", "2026-01-01")
	run := db.NewRun("r", "b", "running", "2026-01-01")
	thread := "thread-1"
	run.NativeSessionID = &thread
	hist := c.lcSend.peers.CodexHistory
	host := c.lcRun.peers.CodexHistory()
	delivery := hist.(codexDeliveryHistory)
	if delivery.host != host {
		t.Fatal("run and delivery did not share the wired history host")
	}
	for _, enabled := range []bool{false, true} {
		ledgerConfig(t, c, fmt.Sprintf("[codex_history]\nenabled = %t\n", enabled))
		before := c.deny.Calls()
		_, binding, eligible := codexrollout.Eligible(ctx, host, bot, run)
		if eligible != enabled || (eligible && binding.ThreadID != thread) {
			t.Fatalf("enabled=%v: eligible=%v binding=%+v", enabled, eligible, binding)
		}
		mark, ok := hist.Mark(ctx, bot, run)
		var denied int64
		if enabled {
			denied = 1
		}
		if ok || mark != nil || c.deny.Calls()-before != denied || c.deny.CallsFor("codex app-server") != denied {
			t.Fatalf("enabled=%v: mark=%+v, evidence=%v, refused=%d", enabled, mark, ok, c.deny.Calls()-before)
		}
	}
}

type codexParityIdentities struct{}

func (codexParityIdentities) ForHost(context.Context, string, string) *ports.IdentityInfo { return nil }
func (codexParityIdentities) LocalHome() string                                           { return "/fake/home" }

type codexParityHistoryHost struct {
	codexrollout.CodexHistoryHost
	source codexrollout.HistorySource
}

func (h codexParityHistoryHost) Source() codexrollout.HistorySource { return h.source }
func (codexParityHistoryHost) CodexProgram(context.Context) string  { return "/fake/codex" }

func TestTheCodexDeliveryMarkClosesTheProcessThatConfirmedThePrompt(t *testing.T) {
	log := portstest.NewCallLog()
	spawner := portstest.NewFakeStdioSpawner(log)
	spawner.Script(portstest.StdioScript{Replies: [][]string{
		{`{"id":1,"result":{}}`}, nil,
		{`{"id":2,"result":{"data":[{"turnId":"t","item":{"type":"userMessage","id":"u","content":[{"type":"text","text":"a prompt"}]}}],"nextCursor":null}}`},
	}})
	history := codexDeliveryHistory{host: codexParityHistoryHost{source: &codexrollout.AppServerSource{Spawner: spawner, ClientVersion: "test-version"}}}
	home := "/fake/codex-home"
	mark := &codexDeliveryMark{mark: codexrollout.Mark{Binding: codexrollout.Binding{Host: "local", CodexHome: &home, ThreadID: "thread-1"}}}
	if !history.Landed(t.Context(), mark, "a prompt") {
		t.Fatal("scripted prompt was not confirmed")
	}
	processes := spawner.Processes()
	if len(processes) != 1 || processes[0].Closed() || processes[0].Spec.Program != "/fake/codex" || len(processes[0].Spec.Args) != 1 || processes[0].Spec.Args[0] != "app-server" || processes[0].Spec.Env["CODEX_HOME"] != home {
		t.Fatalf("child processes = %+v", processes)
	}
	if err := mark.Close(); err != nil || mark.conn != nil || !processes[0].Closed() {
		t.Fatalf("close = %v, mark = %+v, closed = %v", err, mark, processes[0].Closed())
	}
	if err := mark.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}
