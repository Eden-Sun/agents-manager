package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l33Config struct {
	ports.ConfigReader
	reads int
}

func (c *l33Config) AgentsFresh(context.Context) (ports.AgentsConfig, error) {
	c.reads++
	if c.reads == 1 {
		return ports.AgentsConfig{}, errors.New("cannot read config")
	}
	return ports.AgentsConfig{UserTimeZone: "Asia/Taipei"}, nil
}

type l33Hosts struct{ setup.Hosts }

func (l33Hosts) Lookup(_ context.Context, name string) (setup.Host, bool) {
	return setup.Host{Name: name, Fence: ports.HostFence{HostID: name, Generation: 3}}, true
}

func (l33Hosts) Home(context.Context, ports.HostFence) (string, error) { return "/fixture", nil }

type l33Clock struct {
	ports.Clock
	waits []time.Duration
}

func (c *l33Clock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return nil
}

type l33Tasks struct{ ports.BgTasks }

func (l33Tasks) Go(ctx context.Context, _ string, fn func(context.Context)) { fn(ctx) }

type l33Exec struct {
	ports.HostExecPort
	config        *l33Config
	hooks         int
	installs      int
	reads, writes []string
}

func (e *l33Exec) Exec(_ context.Context, f ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if f.HostID == "target" && strings.Contains(script, "AM_HOOKS_DONE") {
		e.hooks++
		return ports.ExecResult{Stdout: "AM_HOOKS_DONE 1\n"}, nil
	}
	if e.config.reads != 2 || f.HostID != "target" || f.Generation != 3 {
		return ports.ExecResult{}, errors.New("wrong host or configuration")
	}
	if strings.HasPrefix(script, "KG=") {
		e.installs++
		return ports.ExecResult{Stdout: "AM_KG_UPDATED\n"}, nil
	}
	_, rest, _ := strings.Cut(script, "/bots/")
	id, _, _ := strings.Cut(rest, "'")
	if strings.Contains(script, "AM_SETTINGS_EOF") {
		e.writes = append(e.writes, id)
		return ports.ExecResult{Stdout: "AM_GUARD_WRITTEN\n"}, nil
	}
	e.reads = append(e.reads, id)
	return ports.ExecResult{Stdout: "AM_SIG:old\n"}, nil
}

func TestL33ConnectionRetriesTheConfigThenRefreshesOnlyRunningBotsOnThatHost(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, `
 UPDATE projects SET host='target';
 UPDATE bots SET inject_hooks=1,identity=NULL;
 INSERT INTO projects(id,path,label,host,created_at) VALUES ('other','/other','other','elsewhere','t');
 INSERT INTO bots(id,project_id,name,kind,inject_hooks,hook_token,created_at) VALUES
 ('second','p','second','claude',1,'t2','t'),('away','other','away','claude',1,'t3','t'),('ended','p','ended','claude',1,'t4','t'),('off','p','off','claude',0,'t5','t');
 INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES
 ('r2','second','running','idle','t'),('r3','away','running','idle','t'),('r4','ended','exited','unknown','t'),('r5','off','running','idle','t');
 `)
	g := &c.lcRun.guards
	g.Connected = func(_ context.Context, host string) bool { return host == "target" }
	cfg := &l33Config{}
	exec := &l33Exec{config: cfg}
	clock := &l33Clock{Clock: c.rt.Clock}
	c.rt.Clock, c.rt.BgTasks = clock, l33Tasks{}
	g.Run.Setup.Hosts, g.Run.Setup.Config, g.Run.Setup.Exec = l33Hosts{}, cfg, exec
	c.hosts.conns.peers.AfterTighten(t.Context(), "target")
	slices.Sort(exec.reads)
	slices.Sort(exec.writes)
	want := []string{"b", "second"}
	if cfg.reads != 2 || !slices.Equal(clock.waits, []time.Duration{time.Minute}) || exec.installs != 1 || exec.hooks != 2 || !slices.Equal(exec.reads, want) || !slices.Equal(exec.writes, want) {
		t.Fatalf("hooks=%d config reads=%d waits=%v installs=%d reads=%v writes=%v", exec.hooks, cfg.reads, clock.waits, exec.installs, exec.reads, exec.writes)
	}
}

func TestL33ShadowGuardInstallStopsAtTheDenyPort(t *testing.T) {
	c := shadowCore(t, nil)
	g := c.lcRun.guards
	g.Connected = func(context.Context, string) bool { return true }
	g.Run.Setup.Hosts = l33Hosts{}
	g.Run.Setup.Config = &l33Config{reads: 1}
	deny, ok := g.Run.Setup.Exec.(*denyPort)
	if !ok {
		t.Fatalf("shadow exec=%T", g.Run.Setup.Exec)
	}
	before := deny.CallsFor("host exec")
	err := g.Once(t.Context(), "target")
	if err == nil || !strings.Contains(err.Error(), "shadow") || deny.CallsFor("host exec") != before+2 {
		t.Fatalf("install err=%v denied=%d", err, deny.CallsFor("host exec")-before)
	}
}
