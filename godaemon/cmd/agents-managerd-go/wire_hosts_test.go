package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const liveHostsConfig = `[server]
herdr_session = "am-shadow"

[[hosts]]
name = "gpu"
ssh = "u@gpu"
herdr_session = "am-gpu"
`

func hostsCore(t *testing.T) *core {
	t.Helper()
	return shadowCore(t, func(o *options) {
		if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(liveHostsConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

func runRecovery(t *testing.T, c *core) {
	t.Helper()
	steps := slices.Clone(c.recover)
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].order < steps[j].order })
	for _, s := range steps {
		if err := s.run(context.Background()); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
	}
}

func TestHostsWiringFillsItsReplayPortsFromAShadowCopyOfTheConfig(t *testing.T) {
	c := hostsCore(t)
	for name, p := range map[string]ports.ModeMarker{
		"ConfigReader": c.rt.ConfigReader, "HostRuntime": c.rt.HostRuntime, "DaemonConnection": c.rt.DaemonConnection,
		"KindProbe": c.rt.KindProbe, "RunPaneReader": c.rt.RunPaneReader, "StyledPaneReader": c.rt.StyledPaneReader, "PaneProbe": c.rt.PaneProbe,
	} {
		if p == nil || p.PortMode() != ports.ModeReplay {
			t.Fatalf("%s = %v", name, p)
		}
	}
	if _, pending := pendingPorts["ConfigProjection"]; !pending {
		t.Fatal("ConfigProjection stays pending until projection.rs is ported")
	}
	if got := c.hosts.cfg.Path(); filepath.Dir(got) != c.shadowRoot {
		t.Fatalf("config store must live in the shadow dir, got %s", got)
	}
	if c.rt.ConfigReader.Path() != c.hosts.cfg.Path() {
		t.Fatal("reader and writer must be the same shadow file")
	}
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error {
		on := true
		cfg.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live, _ := os.ReadFile(filepath.Join(c.opts.dataDir, "config.toml"))
	if string(live) != liveHostsConfig {
		t.Fatalf("the live config must stay untouched:\n%s", live)
	}
}

func TestHostsAdaptersReachTheRealImplementationOnTheShadowDB(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	if _, err := c.conn.Exec(`INSERT INTO projects(id,path,label,host,created_at) VALUES('pl','/l','l','local','t'),('pg','/g','g','gpu','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('bl','pl','a','claude','h1','t'),('bg','pg','b','claude','h2','t');`); err != nil {
		t.Fatal(err)
	}
	if !db.IsShadow(c.conn) {
		t.Fatal("not a shadow DB")
	}
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bl", "local"); err != nil || got == nil || *got != "am-shadow" {
		t.Fatalf("local session = %v %v", got, err)
	}
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bg", "gpu"); err != nil || got != nil {
		t.Fatalf("hosts are not applied before recovery: %v %v", got, err)
	}
	if c.opts.shadowRun {
		t.Fatal("buildCore without --shadow-run")
	}
	runRecovery(t, c)
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bg", "gpu"); err != nil || got == nil || *got != "am-gpu" {
		t.Fatalf("remote session after hosts-apply-config = %v %v", got, err)
	}
	if c.rt.DaemonConnection.DaemonConnected() {
		t.Fatal("shadow never claims a herdr connection")
	}
	before := c.deny.Calls()
	if found, err := c.rt.KindProbe.ProbeKind(ctx, "gpu", "claude"); err != nil || found != nil {
		t.Fatalf("kind probe in shadow = %v %v", found, err)
	}
	if c.deny.Calls() == before {
		t.Fatal("the kind probe must hit the deny port, not ssh")
	}
	if got, err := c.rt.RunPaneReader.ReadRunPane(ctx, "bl", nil, "p1", ports.PaneReadVisible, 10); err == nil && got != nil {
		t.Fatalf("no herdr connection in shadow: %v", *got)
	}
}

func TestExternalAccessInShadowNeverBindsAndCclassSeesTheSameStore(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	runRecovery(t, c)
	before := c.deny.Calls()
	unlock, err := c.hosts.external.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enableErr := c.hosts.external.Enable(ctx)
	unlock()
	if enableErr == nil || c.hosts.external.AllowLAN() || c.deny.Calls() == before {
		t.Fatalf("enable in shadow must be refused by the deny port: %v", enableErr)
	}
	const token = "ui-w6-token"
	var upstream []string
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = append(upstream, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	get := func(groups string) (int, map[string]any) {
		t.Setenv(deps.P2GroupsEnv, groups)
		upstream = nil
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/settings/external-access", nil)
		r.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, _ := get(""); code != http.StatusTeapot || len(upstream) != 1 {
		t.Fatalf("group off goes to Rust: %d %v", code, upstream)
	}
	code, body := get("cclass")
	if code != http.StatusOK || len(upstream) != 0 || body["enabled"] != false || body["available"] != false {
		t.Fatalf("group on is served by Go: %d %v %v", code, body, upstream)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		on := true
		cfg.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, body := get("cclass"); body["enabled"] != true {
		t.Fatalf("cclass must read the same config store the hosts wiring writes: %v", body)
	}
}
