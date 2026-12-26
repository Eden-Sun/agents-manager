package main

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func shadowOptions(t *testing.T) options {
	t.Helper()
	live, _ := testdb.Fresh(t, "")
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	return options{dataDir: live, shadowDB: shadowPath, mode: ports.ModeReplay, port: 7791, exe: "/x/agents-managerd-go", state: appstate.New("")}
}

func shadowCore(t *testing.T, edit func(*options)) *core {
	t.Helper()
	opts := shadowOptions(t)
	if edit != nil {
		edit(&opts)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.state.Stop()
		c.conn.Close()
	})
	return c
}

func TestShadowCoreCleanupClosesItsDatabasePools(t *testing.T) {
	var c *core
	t.Run("build", func(t *testing.T) {
		c = shadowCore(t, nil)
	})
	pools := map[string]*sql.DB{"core": c.conn, "maintenance": c.run.maintenance}
	for name, pool := range pools {
		if pool == nil {
			t.Errorf("%s pool was never opened", name)
		} else if err := pool.Ping(); err == nil || !strings.Contains(err.Error(), "database is closed") {
			t.Errorf("%s pool is still open after the test that built it: %v", name, err)
		}
	}
}

func TestCoreValidatesInShadowMode(t *testing.T) {
	c := shadowCore(t, nil)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	unchecked := []string{"eventbus", "lifecycle_agyimages", "lifecycle_codexhistory", "lifecycle_observe_bind", "misc_state", "api_botstart",
		"projects_api", "botops_api", "runners_watch", "ai_text", "relay_sweep", "lifecycle_relaywatch", "lifecycle_finish", "outbox", "meta_autostop"}
	for _, name := range unchecked {
		if !slices.ContainsFunc(domains, func(d domain) bool { return d.name == name }) {
			t.Errorf("%s is listed as having no wiring struct but is not a domain", name)
		}
	}
	if n := len(c.wirings()); n != len(domains)-len(unchecked) {
		t.Fatalf("every domain but %v needs its wiring struct checked: %d wirings, %d domains", unchecked, n, len(domains))
	}
	if !c.rt.DBContext.IsShadow() || c.rt.Mode != ports.ModeReplay {
		t.Fatalf("core must sit on the shadow pool in replay mode, got shadow=%v mode=%s", c.rt.DBContext.IsShadow(), c.rt.Mode)
	}
	if got := c.rt.RuntimeMeta.DataDir(); !pathsEqual(got, filepath.Dir(c.opts.shadowDB)) || pathsEqual(got, c.opts.dataDir) {
		t.Fatalf("shadow data dir must be the shadow db's directory, got %s", got)
	}
	rt := reflect.ValueOf(c.rt)
	for i := 0; i < rt.NumField(); i++ {
		name := rt.Type().Field(i).Name
		if name == "Mode" {
			continue
		}
		if _, pending := pendingPorts[name]; pending != rt.Field(i).IsNil() {
			t.Errorf("rt.%s: nil=%v but pendingPorts listed=%v", name, rt.Field(i).IsNil(), pending)
		}
	}
}

func TestValidateReportsEveryKindOfHole(t *testing.T) {
	type svcDeps struct {
		Pane  interface{ X() }
		Clock func()
	}
	type svc struct {
		Deps svcDeps
	}
	type sampleWiring struct {
		queue *svc
		stop  *svc
		hook  func()
	}
	got := nilFields(reflect.ValueOf(sampleWiring{queue: &svc{}, stop: nil, hook: nil}), "sample", true)
	want := []string{"sample.queue.Deps.Pane 是 nil", "sample.queue.Deps.Clock 是 nil", "sample.stop 是 nil", "sample.hook 是 nil"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}

	c := shadowCore(t, nil)
	c.rt.HostExec = nil
	c.rt.ConfigProjection = projectionStub{}
	pendingPorts["ConfigProjection"] = "test"
	t.Cleanup(func() { delete(pendingPorts, "ConfigProjection") })
	c.loops = []loop{{name: "keep-warm", run: func(context.Context) {}}, {name: "keep-warm", run: func(context.Context) {}}, {name: "made-up", run: func(context.Context) {}}}
	err := c.validate()
	if err == nil {
		t.Fatal("validate must fail")
	}
	for _, part := range []string{"rt.HostExec 是 nil", "rt.ConfigProjection 已接上", "背景迴圈名稱重複：keep-warm", "背景迴圈 made-up 沒登記"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("validate error lacks %q:\n%v", part, err)
		}
	}
}

func TestOnlyWirePortsBuildsSideEffectingPorts(t *testing.T) {
	rules := []struct {
		call string
		file string
		max  int
	}{
		{"db.OpenShadowRW(", "wire_shadow.go", 1},
		{"shadow.New", "wire_shadow.go", 2},
		{"db.NewCoreStore(", "wire.go", 1},
		{"eventbus.NewBus(", "wire.go", 1},
		{"eventbus.NewTurnBus(", "wire.go", 1},
		{"intents.NewHolds(", "wire.go", 1},
		{"appstate.Daemon(", "wire.go", 1},
		{"events.NewWorker(", "wire_events.go", 1},
		{"botstatus.New(", "wire_events.go", 1},
		{"hostauth.New(", "wire_hosts.go", 1},
		{"config.OpenShadowStore(", "wire_hosts.go", 1},
		{"herdr.New", "wire_ports.go", 1},
		{"hostexec.New", "wire_ports.go", 1},
		{"localfs.New(", "wire_ports.go", 1},
		{"apibotcore.NewLiveHTTP(", "wire_ports.go", 1},
		{"anthropic.ModelsClient{", "wire_ports.go", 1},
		{"webpush.NewHTTPSender(", "wire_ports.go", 1},
		{"hostexec.Stdio{", "wire_ports.go", 1},
		{"hostexec.SSH{", "wire_ports.go", 1},
		{"newHerdrClient(", "wire_ports.go", 4},
		{"net.Listen(", "", 0},
		{"http.DefaultClient", "", 0},
		{"http.DefaultTransport", "", 0},
		{"c.deny", "wire_ports.go", 1},
		{"appstate.New(", "", 0},
		{"db.Open(", "", 0},
		{"db.OpenRW(", "", 0},
		{"config.OpenStore(", "", 0},
	}
	files, err := filepath.Glob("wire*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		seen++
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			if r.call == "c.deny" && name == "wire_deploy.go" {
				if n := strings.Count(string(raw), r.call); n > 1 {
					t.Errorf("%s has %d direct denial references, want at most the one sealed during assembly", name, n)
				}
				continue
			}
			n := strings.Count(string(raw), r.call)
			if n == 0 {
				continue
			}
			if name != r.file {
				t.Errorf("%s calls %s; only %q may", name, r.call, r.file)
			} else if n > r.max {
				t.Errorf("%s calls %s %d times; the object must be built once", name, r.call, n)
			}
		}
	}
	if seen < 17 {
		t.Fatalf("expected wire.go, wire_ports.go, wire_shadow.go and fourteen domain files, scanned %d", seen)
	}
}

func TestEveryLoopIsNamedOnceAndJoined(t *testing.T) {
	started := make(chan string, 2)
	stepRan := []string{}
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	c.recover = []step{
		{order: 20, name: "second", run: func(context.Context) error { stepRan = append(stepRan, "second"); return nil }},
		{order: 10, name: "first", run: func(context.Context) error { stepRan = append(stepRan, "first"); return nil }},
	}
	wait := func(name string) func(context.Context) {
		return func(ctx context.Context) {
			started <- name
			<-ctx.Done()
		}
	}
	c.loops = []loop{{name: "keep-warm", run: wait("keep-warm")}, {name: "status-repair", restartable: true, run: wait("status-repair")}}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stepRan, []string{"first", "second"}) {
		t.Fatalf("recovery steps must run by order, got %v", stepRan)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("loops did not start")
		}
	}
	if got := c.state.Background.Unfinished(); !reflect.DeepEqual(got, []string{"keep-warm", "status-repair"}) {
		t.Fatalf("running loops = %v", got)
	}
	cancel()
	if left := c.state.Background.WaitFor(5 * time.Second); len(left) != 0 {
		t.Fatalf("caller cancellation left %v", left)
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
	if err := c.conn.Ping(); err == nil {
		t.Fatal("shutdown must close the shadow pool")
	}
}

func TestShutdownGivesUpOnStuckWorkAndClosesInOrder(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	c.bgWait = 50 * time.Millisecond
	c.httpWait = 50 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	c.loops = []loop{{name: "title-poller", run: func(context.Context) { <-release }}}
	var order []string
	c.onShutdown = []func(){
		func() { order = append(order, "first-registered:"+pingState(c)) },
		func() { order = append(order, "last-registered:"+pingState(c)) },
	}
	inFlight := make(chan struct{})
	srv := &http.Server{Addr: "127.0.0.1:0", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(inFlight)
		<-release
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	go http.Get("http://" + ln.Addr().String() + "/")
	<-inFlight
	c.start(context.Background())
	left := c.shutdown(srv)
	if !reflect.DeepEqual(left, []string{"title-poller"}) {
		t.Fatalf("stuck loop must be named, got %v", left)
	}
	if !reflect.DeepEqual(order, []string{"last-registered:open", "first-registered:open"}) {
		t.Fatalf("shutdown hooks must run in reverse before the pool closes, got %v", order)
	}
	select {
	case <-c.state.Shutdown():
	default:
		t.Fatal("shutdown must cancel the lifecycle context")
	}
}

type projectionStub struct{}

func (projectionStub) PortMode() ports.Mode { return ports.ModeReplay }
func (projectionStub) UpdateAndProject(context.Context, func(map[string]any) error) error {
	return nil
}

func pingState(c *core) string {
	if c.conn.Ping() != nil {
		return "closed"
	}
	return "open"
}

func TestLifetimeEndsOnlyAtShutdown(t *testing.T) {
	c := shadowCore(t, nil)
	life := c.lifetime()
	request, end := context.WithCancel(life)
	end()
	if life.Err() != nil || request.Err() == nil {
		t.Fatal("the daemon lifetime must outlive a context derived from it")
	}
	if _, ok := life.Deadline(); ok || life.Value("k") != nil {
		t.Fatal("the daemon lifetime carries no deadline and no values")
	}
	derived, stop := context.WithCancel(life)
	defer stop()
	c.shutdown(nil)
	select {
	case <-life.Done():
	default:
		t.Fatal("the daemon lifetime must end at shutdown")
	}
	if !errors.Is(life.Err(), context.Canceled) {
		t.Fatalf("lifetime error = %v", life.Err())
	}
	select {
	case <-derived.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("contexts derived from the lifetime must end with it")
	}
}

func TestStartDoesNothingWithoutShadowRun(t *testing.T) {
	c := shadowCore(t, nil)
	ran := false
	c.recover = []step{{order: 1, name: "s", run: func(context.Context) error { ran = true; return nil }}}
	c.loops = []loop{{name: "keep-warm", run: func(context.Context) { ran = true }}}
	c.start(context.Background())
	c.state.Background.Wait()
	if ran {
		t.Fatal("--shadow-db alone must not run recovery or loops")
	}
}

func TestWireFunctionsDoNotSpawn(t *testing.T) {
	c := shadowCore(t, nil)
	if left := c.state.Background.Unfinished(); len(left) != 0 {
		t.Fatalf("wire functions started background work: %v", left)
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("wire functions reached out %d times", n)
	}
}

func TestLiveModeIsRefusedInP3(t *testing.T) {
	for _, mode := range []ports.Mode{ports.ModeLive, ""} {
		opts := shadowOptions(t)
		opts.mode = mode
		if c, err := buildCoreForTest(t, opts); err == nil {
			c.conn.Close()
			t.Fatalf("mode %q must be refused", mode)
		}
	}
	opts := shadowOptions(t)
	opts.shadowDB = filepath.Join(opts.dataDir, db.FileName)
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.conn.Close()
		t.Fatal("the live database must never be opened as the shadow pool")
	}
	if err := run([]string{"--shadow-run"}); err == nil || !strings.Contains(err.Error(), "--shadow-db") {
		t.Fatalf("--shadow-run without --shadow-db must be refused, got %v", err)
	}
}

func TestShadowPortsRefuseTheOutsideWorld(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	outside := filepath.Join(c.opts.dataDir, "leak")
	fsys := c.rt.LocalFS
	if err := fsys.WriteFileAtomic(ctx, outside, []byte("x"), 0o600); err == nil {
		t.Fatal("write outside the shadow directory must be refused")
	}
	if err := fsys.MkdirAll(ctx, filepath.Join(c.shadowRoot, "..", "escape"), 0o700); err == nil {
		t.Fatal("a path that climbs out of the shadow directory must be refused")
	}
	if err := fsys.Rename(ctx, filepath.Join(c.shadowRoot, "a"), outside); err == nil {
		t.Fatal("rename to outside must be refused")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("nothing may land outside, stat err=%v", err)
	}
	inside := filepath.Join(c.shadowRoot, "bots", "b1", "note")
	if err := fsys.MkdirAll(ctx, filepath.Dir(inside), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsys.WriteFileAtomic(ctx, inside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.rt.HostExec.Exec(ctx, ports.HostFence{}, "true", nil); err == nil {
		t.Fatal("host exec must be refused")
	}
	if _, _, err := c.rt.ProcEnv.ReadEnv(ctx, "local", 1); err == nil {
		t.Fatal("proc env must be refused")
	}
	if _, err := c.deny.PostPush(ctx, ports.PushHTTPRequest{}); err == nil {
		t.Fatal("web push must be refused")
	}
	if _, err := c.deny.RoundTrip(nil); err == nil {
		t.Fatal("api http must be refused")
	}
	if got := c.deny.Calls(); got != 7 {
		t.Fatalf("every refusal must be counted, got %d", got)
	}
	var pe *ports.PortError
	if _, err := c.deny.RoundTrip(nil); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("refusals must be PortUnavailable, got %v", err)
	}
}
