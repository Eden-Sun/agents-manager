package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

type modeTestSideEffects struct{ count atomic.Int64 }

func (*modeTestSideEffects) PortMode() ports.Mode { return ports.ModeLive }

func (p *modeTestSideEffects) RoundTrip(*http.Request) (*http.Response, error) {
	p.count.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

func (p *modeTestSideEffects) StartMaster(context.Context, string, []string) (ports.SSHMaster, error) {
	p.count.Add(1)
	return nil, errors.New("test SSH")
}

func (p *modeTestSideEffects) Control(context.Context, []string) ([]byte, error) {
	p.count.Add(1)
	return nil, nil
}

func (p *modeTestSideEffects) PostPush(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	p.count.Add(1)
	return ports.PushHTTPResponse{}, nil
}

func (p *modeTestSideEffects) Spawn(context.Context, ports.StdioSpec) (ports.StdioProcess, error) {
	p.count.Add(1)
	return nil, errors.New("test process")
}

func (p *modeTestSideEffects) Run(context.Context, string, ...string) (deploynow.Output, error) {
	p.count.Add(1)
	return deploynow.Output{}, nil
}

func (p *modeTestSideEffects) Kick(context.Context) error              { p.count.Add(1); return nil }
func (p *modeTestSideEffects) FetchMain(context.Context, string) error { p.count.Add(1); return nil }
func (p *modeTestSideEffects) WriteRequest(context.Context, string, []byte) error {
	p.count.Add(1)
	return nil
}
func (p *modeTestSideEffects) RemoveRequest(context.Context, string) error {
	p.count.Add(1)
	return nil
}

type modeTestHerdr struct{ *portstest.FakeHerdrPort }

func (modeTestHerdr) PortMode() ports.Mode { return ports.ModeLive }

type modeTestHostExec struct{ *portstest.FakeHostExecPort }

func (modeTestHostExec) PortMode() ports.Mode { return ports.ModeLive }

type modeTestPaneProbe struct{ *portstest.FakePaneProbe }

func (modeTestPaneProbe) PortMode() ports.Mode { return ports.ModeLive }

func TestLivePortsAssembleWithCountingConnectionsAndSchedules(t *testing.T) {
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	configuredHTTP := c.outbound.http
	if configuredHTTP.PortMode() != ports.ModeLive || c.outbound.ssh.PortMode() != ports.ModeLive ||
		c.outbound.push.PortMode() != ports.ModeLive || c.outbound.stdio.PortMode() != ports.ModeLive {
		t.Fatal("network/process connectors must select live mode")
	}
	out := &modeTestSideEffects{}
	c.outbound.http = out
	c.outbound.ssh = out
	c.outbound.push = out
	c.outbound.stdio = out
	c.outbound.deployGit = out
	c.outbound.deployActions = out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		out.count.Add(1)
		return nil, errors.New("test listener")
	}
	log := portstest.NewCallLog()
	c.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(log)}
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("assembly invoked effects: live %d, replay %d", out.count.Load(), c.deny.Calls())
	}
	if c.schedules.live == nil || c.schedules.live.runner == nil {
		t.Fatal("the live selection must build the schedules runner")
	}
	model, ok := c.schedules.live.host.OutcomeModel().(schedules.APIModel)
	if !ok || c.schedules.peers.ClaudeAPI == nil || c.schedules.peers.ClaudeAPI() != model.API ||
		model.API.Settings == nil || model.API.Keys == nil || model.API.Ledger == nil || model.API.Spend == nil || model.API.Clock == nil {
		t.Fatal("the schedules runner must share a fully assembled Claude API")
	}

	if got := effectsInWiring(c, "main.denyPort", "main.shadowDeployActions", "main.shadowHerdrRoutes", "shadow.ReplayHerdr", "shadow.ReplayLLM"); len(got) != 0 {
		t.Fatalf("live wiring selected replay effects: %v", got)
	}
	if c.rt.ProcEnv == nil || c.rt.ProcEnv.PortMode() != ports.ModeLive ||
		c.rt.JudgeLLM == nil || c.rt.JudgeLLM.PortMode() != ports.ModeLive {
		t.Fatal("formal process environment and judge must be wired")
	}
	got := c.validatePorts()
	slices.Sort(got)
	want := []string{"live mode must not use shadow DB"}
	if !slices.Equal(got, want) {
		t.Fatalf("live wiring gaps = %q, want %q", got, want)
	}

	req, err := http.NewRequest(http.MethodGet, "https://invalid.example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.ai.http.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if out.count.Load() != 1 {
		t.Fatal("the composed HTTP dependency did not reach the counting connection")
	}
}

func effectsInWiring(c *core, names ...string) []string {
	seen := map[any]bool{}
	found := map[string]bool{}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		t := v.Type()
		if v.Kind() == reflect.Pointer {
			if v.IsNil() || t == reflect.TypeFor[*core]() {
				return
			}
			key := struct {
				addr uintptr
				t    reflect.Type
			}{v.Pointer(), t}
			if seen[key] {
				return
			}
			seen[key] = true
			walk(v.Elem())
			return
		}
		if slices.Contains(names, t.String()) {
			found[t.String()] = true
		}
		if strings.HasPrefix(t.PkgPath(), "database/") || t.PkgPath() == "sync" || t.PkgPath() == "sync/atomic" || t.PkgPath() == "net/http" {
			return
		}
		kind := v.Kind()
		switch {
		case kind == reflect.Interface:
			walk(v.Elem())
		case kind == reflect.Struct:
			for i := range v.NumField() {
				walk(v.Field(i))
			}
		case kind == reflect.Slice || kind == reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(c.rt))
	walk(reflect.ValueOf(c.outbound))
	for _, wiring := range c.wirings() {
		walk(reflect.ValueOf(wiring.value))
	}
	out := make([]string, 0, len(found))
	for name := range found {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestShadowPortsRejectLiveSideEffectAdapters(t *testing.T) {
	c := shadowCore(t, nil)
	if got := effectsInWiring(c, "core.liveHTTP", "hostexec.Port", "hostexec.SSH", "hostexec.Stdio", "webpush.HTTPSender",
		"herdrport.Port", "memproc.LivePaneProbe", "paneidentity.LiveProcEnv", "judge.LiveLLM", "deploynow.ExecGit", "deploynow.LiveActions"); len(got) != 0 {
		t.Fatalf("shadow core contains live side-effect adapters: %v", got)
	}
	if _, ok := c.rt.PaneProbe.(*memproc.LivePaneProbe); ok {
		t.Fatal("shadow must never use the host process probe")
	}
	if c.schedules.live == nil || c.schedules.live.runner == nil {
		t.Fatal("the replay selection must keep the schedules runner")
	}
	apibotExec(t, c, `
INSERT INTO projects (id,path,label,created_at) VALUES ('sp','/test/schedule','schedule','2026-01-01T00:00:00Z');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('sb','sp','schedule-bot','claude','fixture','2026-01-01T00:00:00Z');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('sc','sb','2026-01-01T00:00:00Z');
INSERT INTO turns (id,conversation_id,origin,status,delivery,created_at,completed_at) VALUES ('st','sc','web','completed','ok','2026-01-01T00:00:00Z','2026-01-01T00:00:01Z');
INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES ('sm','sc','st','assistant','A short status update.','hook','2026-01-01T00:00:01Z');
INSERT INTO schedules (id,project_id,bot_id,name,prompt,mode,tz,spec_json,enabled,generation,notify,created_at,updated_at)
VALUES ('ss','sp','sb','test-schedule','test-prompt','daily','UTC','{"mode":"daily","time":"09:00"}',0,1,'never','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
INSERT INTO schedule_occurrences (id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,turn_id,attempt_no,created_at,updated_at)
VALUES ('so','ss','scheduled','2026-01-01T00:00:00Z',1,'sb','test-prompt','queued','st',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
`)
	if _, ok := c.schedules.live.host.OutcomeModel().(schedules.Unclassified); !ok {
		t.Fatal("replay must classify without HTTP")
	}
	done := make(chan error, 1)
	c.state.Background.Go(context.Background(), "test schedule cycle", func(ctx context.Context) {
		done <- c.schedules.live.runner.Tick(ctx)
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var status string
	if err := c.conn.QueryRow("SELECT status FROM schedule_occurrences WHERE id='so'").Scan(&status); err != nil || status != "done" {
		t.Fatalf("the schedules tick must settle the occurrence, status = %q, error = %v", status, err)
	}
	if got := c.deny.Calls(); got != 0 {
		t.Fatalf("the schedules tick attempted %d side effects", got)
	}
}

func TestCommandLineStillRejectsLiveMode(t *testing.T) {
	err := serve(context.Background(), []string{"--mode", "live"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -mode") {
		t.Fatalf("live mode request = %v", err)
	}
}
