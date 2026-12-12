package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type l21Progress struct{ calls *portstest.CallLog }

func (p l21Progress) ArmProgress(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	p.calls.Record("progress", "arm", map[string]any{"run": run, "bot": bot, "turn": turn})
}

func TestReplayingTheSameRemoteSpoolAfterTwoReconnectsOpensOnlyOneTurn(t *testing.T) {
	c := shadowCore(t, nil)
	l3Exec(t, c, l3Seed+`
UPDATE projects SET host='remote' WHERE id='p';
UPDATE runs SET native_session_id='sess' WHERE id='r';
`)
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "remote", SSH: "unused", HerdrSession: "test"}})

	spool := c.lcPoll.spool
	root := hosts.RemoteRootFor(spool.Instance, spool.Instance != "")
	claim, err := hookrecv.ClaimScript("b", root)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := hookrecv.AckScript("b", root)
	if err != nil {
		t.Fatal(err)
	}
	const line = `{"bot_id":"b","provider":"claude","run_id":"r","received_at":"2026-12-12T00:00:01.000Z","payload":{"hook_event_name":"UserPromptSubmit","session_id":"sess","prompt_id":"p1","prompt":"replay this once"}}`
	calls := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(calls)
	exec.SetExecResult(claim, ports.ExecResult{Stdout: line + "\n"})
	clock := portstest.NewFakeClock(ports.UnixMillis(time.Date(2026, 12, 12, 0, 0, 1, 0, time.UTC).UnixMilli()))
	c.rt.HostExec, c.rt.HerdrPort, c.rt.Clock = exec, portstest.NewFakeHerdrPort(calls), clock
	spool.Exec, spool.Clock = exec, clock
	c.lcObs.peers.progress = l21Progress{calls}
	if _, err := c.lcObs.hooks.runtime(); err != nil {
		t.Fatal(err)
	}
	c.events.runtime = nil
	worker := events.NewWorker(hookinbox.Inbox{DB: c.store, Clock: clock}, c.events.in.HookProcessor)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	first, next, done := make(chan bool, 1), make(chan struct{}), make(chan bool, 1)
	go func() {
		replay := func() bool {
			_, ok := c.hosts.auth.Reconnect("remote")
			if ok {
				c.hosts.conns.peers.BeforeDetect(ctx, "remote")
			}
			return ok
		}
		first <- replay()
		select {
		case <-next:
			done <- replay()
		case <-ctx.Done():
			done <- false
		}
	}()
	var joined bool
	defer func() {
		cancel()
		if !joined {
			<-done
		}
	}()
	select {
	case ok := <-first:
		if !ok {
			t.Fatal("first reconnect did not find the test host")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if n, err := worker.DrainOnce(ctx); err != nil || n != 1 {
		t.Fatalf("first inbox drain = %d, %v", n, err)
	}
	turns := l3Rows(t, c, "SELECT id FROM turns WHERE run_id='r' AND origin='external' AND status='in_flight'")
	if len(turns) != 1 {
		t.Fatalf("first replay opened %d external turns", len(turns))
	}
	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=created_at WHERE id=?", turns[0])

	close(next)
	select {
	case ok := <-done:
		joined = true
		if !ok {
			t.Fatal("second reconnect did not find the test host")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	n, err := worker.DrainOnce(ctx)
	allTurns := l3Rows(t, c, "SELECT id FROM turns WHERE run_id='r'")
	inbox := l3Rows(t, c, "SELECT bot_id||' '||source FROM hook_events WHERE processed_at IS NOT NULL")
	prompts := l3Rows(t, c, "SELECT content FROM messages WHERE role='user'")
	if err != nil || n != 0 || !slices.Equal(allTurns, turns) ||
		!slices.Equal(inbox, []string{"b remote"}) || !slices.Equal(prompts, []string{"replay this once"}) {
		t.Fatalf("second drain=%d error=%v turns=%v processed=%v user messages=%v", n, err, allTurns, inbox, prompts)
	}
	var scripts []string
	var progress []string
	for _, call := range calls.Snapshot() {
		switch call.Port {
		case "host_exec":
			if call.Method != "exec" || call.Detail["host"] != "remote" {
				t.Errorf("unexpected remote call: %v", call)
			}
			scripts = append(scripts, call.Detail["cmd"].(string))
		case "progress":
			if call.Method != "arm" || call.Detail["run"] != "r" || call.Detail["bot"] != "b" {
				t.Errorf("unexpected progress call: %v", call)
			}
			progress = append(progress, call.Detail["turn"].(string))
		default:
			t.Errorf("unexpected external call: %v", call)
		}
	}
	if !slices.Equal(scripts, []string{claim, ack, claim, ack}) || !slices.Equal(progress, turns) {
		t.Fatalf("remote calls=%d expected claim/ack twice, progress=%v expected turn=%v", len(scripts), progress, turns)
	}
}
