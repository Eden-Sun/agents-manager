package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type startupUpdateExec struct {
	modeTestHostExec
	log *portstest.CallLog
}

func (e startupUpdateExec) Exec(_ context.Context, fence ports.HostFence, script string, in []byte) (ports.ExecResult, error) {
	if fence.HostID == hosts.LocalHost && in == nil {
		switch {
		case strings.Contains(script, "echo free") && strings.Contains(script, "read_lock_value"):
			e.log.Record("exec", "lock", nil)
			return ports.ExecResult{Stdout: "free\n"}, nil
		case strings.Contains(script, "AM_VER=%s") && strings.Contains(script, "codex"):
			e.log.Record("exec", "version", nil)
			return ports.ExecResult{Stdout: "AM_VER=codex-cli 1.2.3\n"}, nil
		}
	}
	e.log.Record("exec", "unexpected", map[string]any{"host": fence.HostID, "script": script})
	return ports.ExecResult{}, errors.New("unexpected recovery command")
}

func liveStartupUpdateCore(t *testing.T) (*core, *portstest.CallLog, *modeTestSideEffects) {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	t.Cleanup(func() { c.state.Stop() })
	c.rt = newRuntimeSet(c)
	fakeEffects := &modeTestSideEffects{}
	c.outbound.http = fakeEffects
	c.outbound.ssh = fakeEffects
	c.outbound.push = fakeEffects
	c.outbound.stdio = fakeEffects
	c.outbound.deployGit = fakeEffects
	c.outbound.deployActions = fakeEffects
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		fakeEffects.count.Add(1)
		return nil, errors.New("unexpected recovery listener")
	}
	c.outbound.interfaces = func() ([]netip.Addr, error) {
		fakeEffects.count.Add(1)
		return nil, errors.New("unexpected recovery interface probe")
	}
	log := portstest.NewCallLog()
	c.rt.HostExec = startupUpdateExec{modeTestHostExec{portstest.NewFakeHostExecPort(log)}, log}
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.hostUp.chain.Close)
	t.Cleanup(c.hostUp.updates.Close)
	return c, log, fakeEffects
}

func seedUnfinishedHostUpdates(t *testing.T, c *core) {
	t.Helper()
	now := db.Now()
	l12Exec(t, c, `INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at, host_target)
VALUES ('fixture-update', 'local', 'codex', '1.2.3', 'running', 'installing', 'previous-boot', ?, ?, 'local')`, now, now)
	l12Exec(t, c, `INSERT INTO cli_update_chains (id, status, members, started_at, updated_at)
VALUES ('fixture-chain', 'running', '[]', ?, ?)`, now, now)
	l12Exec(t, c, "INSERT INTO cli_update_chain_members (update_id, chain_id) VALUES ('fixture-update', 'fixture-chain')")
}

func selectHostUpdateRecoverySteps(c *core) {
	c.loops = nil
	c.recover = slices.DeleteFunc(c.recover, func(s step) bool {
		return s.name != "cli-update recover" && s.name != "update-chain recover"
	})
}

func TestLiveStartupRecoversCLIUpdatesBeforeUpdateChains(t *testing.T) {
	c, calls, effects := liveStartupUpdateCore(t)
	seedUnfinishedHostUpdates(t, c)
	selectHostUpdateRecoverySteps(c)
	var order []string
	slices.Reverse(c.recover)
	for i := range c.recover {
		original := c.recover[i]
		c.recover[i].run = func(ctx context.Context) error {
			if c.state.Startup.IsReady() {
				t.Error("startup became ready before host update recovery was scheduled")
			}
			order = append(order, original.name)
			return original.run(ctx)
		}
	}
	events := c.bus.Subscribe()
	defer events.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"cli-update recover", "update-chain recover"}; !slices.Equal(order, want) || !c.state.Startup.IsReady() {
		t.Fatalf("startup recovery order = %v, ready = %v, want %v and ready", order, c.state.Startup.IsReady(), want)
	}

	done := map[string]string{"cli_update_done": "fixture-update", "update_chain_done": "fixture-chain"}
	for len(done) != 0 {
		ev, err := events.Recv(ctx)
		if err != nil {
			t.Fatalf("waiting for recovery results %v: %v", done, err)
		}
		id, want := done[ev.Kind]
		if !want {
			continue
		}
		var payload struct {
			UpdateID string `json:"update_id"`
			ChainID  string `json:"chain_id"`
			OK       bool   `json:"ok"`
		}
		if err := json.Unmarshal(ev.Data(), &payload); err != nil || !payload.OK || (payload.UpdateID != id && payload.ChainID != id) {
			t.Fatalf("%s event = %s (%v)", ev.Kind, ev.Data(), err)
		}
		delete(done, ev.Kind)
	}
	l12Want(t, "recovered update", l12Rows(t, c, "SELECT status FROM cli_updates WHERE id='fixture-update'"), "done")
	l12Want(t, "recovered chain", l12Rows(t, c, "SELECT status FROM cli_update_chains WHERE id='fixture-chain'"), "done")
	var methods []string
	for _, call := range calls.Snapshot() {
		methods = append(methods, call.Port+"/"+call.Method)
	}
	if !slices.Equal(methods, []string{"exec/lock", "exec/version"}) || effects.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects = %v, other live calls = %d, replay calls = %d", methods, effects.count.Load(), c.deny.Calls())
	}
}

func TestReplayStartupDoesNotRecoverHostUpdates(t *testing.T) {
	c := shadowCore(t, func(opts *options) { opts.shadowRun = true })
	t.Cleanup(c.hostUp.chain.Close)
	t.Cleanup(c.hostUp.updates.Close)
	seedUnfinishedHostUpdates(t, c)
	selectHostUpdateRecoverySteps(c)
	if got := len(c.recover); got != 0 {
		t.Fatalf("shadow registered %d host update recovery steps", got)
	}
	if err := c.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	l12Want(t, "unclaimed update", l12Rows(t, c, "SELECT status||'/'||phase FROM cli_updates WHERE id='fixture-update'"), "running/installing")
	l12Want(t, "unclaimed chain", l12Rows(t, c, "SELECT status FROM cli_update_chains WHERE id='fixture-chain'"), "running")
	if got := c.deny.Calls(); got != 0 {
		t.Fatalf("shadow attempted %d external calls", got)
	}
}
