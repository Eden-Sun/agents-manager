package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type codexWireEnv struct{ enabled bool }

func (e codexWireEnv) CodexHistoryEnabled(context.Context) bool { return e.enabled }
func (e codexWireEnv) BotHost(context.Context, string) (string, error) {
	return "local", nil
}
func (e codexWireEnv) CodexHome(context.Context, db.Bot) (string, bool) { return "", false }
func (e codexWireEnv) CachedToolPath(context.Context, string, string) (string, bool) {
	return "", false
}

var _ codexrollout.HistoryEnv = codexWireEnv{}

const (
	codexWireInit      = `{"id":1,"result":{"codexHome":"x"}}`
	codexWireOldItem   = `{"id":2,"result":{"data":[{"turnId":"t0","item":{"type":"userMessage","id":"u0","content":[{"type":"text","text":"舊的"}]}}],"nextCursor":null}}`
	codexWirePromptRow = `{"id":2,"result":{"data":[{"turnId":"t1","item":{"type":"userMessage","id":"u1","content":[{"type":"text","text":"跑測試"}]}},{"turnId":"t0","item":{"type":"userMessage","id":"u0","content":[{"type":"text","text":"舊的"}]}}],"nextCursor":null}}`
)

func codexWireBot() db.Bot { return db.Bot{ID: "bot-1", Kind: "codex"} }

func codexWireRun() db.Run {
	thread := "thread-1"
	return db.Run{ID: "run-1", NativeSessionID: &thread}
}

func codexWireHost(spawner *portstest.FakeStdioSpawner) codexrollout.CodexHistoryHost {
	hook := codexrollout.NewHistoryHook(&codexrollout.AppServerSource{Spawner: spawner, ClientVersion: "0.1.0", CallTimeout: 5 * time.Second})
	return codexrollout.NewHistoryHost(codexWireEnv{enabled: true}, hook)
}

func TestCodexHistoryInShadowRefusesTheAppServerSpawnBeforeAnyProcessStarts(t *testing.T) {
	c := shadowCore(t, nil)
	if c.lcRun.peers == nil || c.lcRun.peers.CodexHistory == nil {
		t.Fatal("codex history is not wired into the run peers")
	}
	host := c.lcRun.peers.CodexHistory()
	src := host.Source()
	if src == nil {
		t.Fatal("codex history has no source")
	}
	before := c.deny.Calls()
	conn, err := src.Open(context.Background(), codexrollout.Binding{Host: "local", ThreadID: "thread-1"}, "codex")
	if err == nil || conn != nil {
		t.Fatalf("shadow must refuse the app-server spawn, got conn=%v err=%v", conn, err)
	}
	if got := c.deny.Calls() - before; got != 1 {
		t.Fatalf("refusals during the open = %d, want exactly one spawn refused", got)
	}
}

func TestCodexHistoryWithTheDefaultOffSettingAsksShadowForNothing(t *testing.T) {
	c := shadowCore(t, nil)
	host := c.lcRun.peers.CodexHistory()
	if host.Enabled(context.Background()) {
		t.Fatal("the shipped default must keep codex history off")
	}
	before := c.deny.Calls()
	if _, ok := codexrollout.MarkBaseline(context.Background(), host, codexWireBot(), codexWireRun()); ok {
		t.Fatal("a disabled history gives no baseline")
	}
	if got := c.deny.Calls() - before; got != 0 {
		t.Fatalf("disabled history touched the spawner %d times; want 0", got)
	}
}

func TestTheChildIsClosedWhenTheSubmissionIsConfirmed(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{{codexWireInit}, nil, {codexWireOldItem}}})
	spawner.Script(portstest.StdioScript{Replies: [][]string{{codexWireInit}, nil, {codexWirePromptRow}}})
	host := codexWireHost(spawner)
	ctx := context.Background()

	mark, ok := codexDeliveryHistory{host}.Mark(ctx, codexWireBot(), codexWireRun())
	if !ok {
		t.Fatal("the baseline should be read from the first child")
	}
	if procs := spawner.Processes(); len(procs) != 1 || !procs[0].Closed() {
		t.Fatal("the baseline child is released as soon as the baseline is read")
	}
	if !(codexDeliveryHistory{host}).Landed(ctx, mark, "跑測試") {
		t.Fatal("the prompt is in the history, so the submission is confirmed")
	}
	procs := spawner.Processes()
	if len(procs) != 2 || procs[1].Closed() {
		t.Fatalf("the confirmation child stays open until the mark is released, processes=%d", len(procs))
	}
	closer, ok := mark.(io.Closer)
	if !ok {
		t.Fatal("the delivery mark must be closable")
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if !procs[1].Closed() {
		t.Fatal("the confirmed submission must close its child")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("a second close must be harmless: %v", err)
	}
}

func TestAFailedConfirmationReadClosesItsChild(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{{codexWireInit}, nil, {codexWireOldItem}}})
	spawner.Script(portstest.StdioScript{Replies: [][]string{{codexWireInit}, nil, {`{"id":2,"error":{"code":-1,"message":"items unavailable"}}`}}})
	host := codexWireHost(spawner)
	ctx := context.Background()

	mark, ok := codexDeliveryHistory{host}.Mark(ctx, codexWireBot(), codexWireRun())
	if !ok {
		t.Fatal("the baseline should be read")
	}
	if (codexDeliveryHistory{host}).Landed(ctx, mark, "跑測試") {
		t.Fatal("a failed read is no evidence of delivery")
	}
	procs := spawner.Processes()
	if len(procs) != 2 || !procs[1].Closed() {
		t.Fatalf("the child of a failed confirmation read must be closed, processes=%d", len(procs))
	}
}

func TestAFailedConfirmationSpawnIsNoEvidenceAndOpensNothing(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{{codexWireInit}, nil, {codexWireOldItem}}})
	spawner.Script(portstest.StdioScript{SpawnErr: ports.NewPortError(ports.PortUnavailable, "gone")})
	host := codexWireHost(spawner)
	ctx := context.Background()

	mark, ok := codexDeliveryHistory{host}.Mark(ctx, codexWireBot(), codexWireRun())
	if !ok {
		t.Fatal("the baseline should be read")
	}
	if (codexDeliveryHistory{host}).Landed(ctx, mark, "跑測試") {
		t.Fatal("a child that cannot start is no evidence of delivery")
	}
	if got := len(spawner.Processes()); got != 1 {
		t.Fatalf("processes = %d, want only the baseline child", got)
	}
}
