package shimrefresh

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seedRows = "INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-live','/test/p-live','live','t','builder','normal');\n" +
	"INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-expert','/test/p-expert','expert','t','builder','expert');\n" +
	"INSERT INTO projects(id,path,label,created_at,host,mode,deleted_at) VALUES('p-gone','/test/p-gone','gone','t','builder','normal','t');\n" +
	"INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-other','/test/p-other','other','t','elsewhere','normal');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-live','p-live','b-live','claude','t1','t');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-gone','p-gone','b-gone','claude','t2','t');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-other','p-other','b-other','claude','t3','t');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('b-deleted','p-live','b-deleted','claude','t4','t','t');\n" +
	"INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-local','/test/p-local','local','t','local','normal');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-local','p-local','b-local','claude','t5','t');\n"

func shadowHandle(t *testing.T, seed string) *sql.DB {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

type fakeHosts struct {
	fence *ports.HostFence
	home  string
}

func (h fakeHosts) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return h.fence, nil
}

func (h fakeHosts) Home(context.Context, ports.HostFence) (string, error) {
	return h.home, nil
}

type shExec struct {
	tmp       string
	calls     int
	failFirst int
	failAll   bool
}

func (e *shExec) PortMode() ports.Mode { return ports.ModeReplay }

func (e *shExec) Exec(ctx context.Context, _ ports.HostFence, _ string, stdin []byte) (ports.ExecResult, error) {
	e.calls++
	if e.failAll || e.calls <= e.failFirst {
		return ports.ExecResult{ExitCode: 255, Stderr: "ssh: connect to host builder: No route to host"}, nil
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-s")
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = append(os.Environ(), "TMPDIR="+e.tmp)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	code := 0
	var exitErr *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errb.String(), ExitCode: code}, nil
}

func (e *shExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("not used")
}

func (e *shExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

type fakeClock struct {
	ports.Clock
	waits     []time.Duration
	onSleep   func()
	cancelled bool
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	if c.onSleep != nil {
		c.onSleep()
	}
	if c.cancelled {
		return context.Canceled
	}
	return nil
}

type fakeTasks struct {
	ports.BgTasks
	names []string
}

func (f *fakeTasks) Go(_ context.Context, name string, fn func(context.Context)) {
	f.names = append(f.names, name)
	fn(context.Background())
}

type staleCall struct {
	host string
	why  *string
}

type fixture struct {
	t         *testing.T
	home      string
	conn      *sql.DB
	exec      *shExec
	clock     *fakeClock
	tasks     *fakeTasks
	connected bool
	stale     []staleCall
	svc       *Service
}

func newFixture(t *testing.T, seed string) *fixture {
	t.Helper()
	f := &fixture{t: t, home: t.TempDir(), connected: true}
	f.conn = shadowHandle(t, "")
	if seed != "" {
		if _, err := f.conn.Exec(seed); err != nil {
			t.Fatal(err)
		}
	}
	store, err := db.NewCoreStore(f.conn)
	if err != nil {
		t.Fatal(err)
	}
	f.exec = &shExec{tmp: t.TempDir()}
	f.clock = &fakeClock{}
	f.tasks = &fakeTasks{}
	svc, err := New(Deps{
		Store:      store,
		Hosts:      fakeHosts{fence: &ports.HostFence{HostID: "builder", Generation: 1}, home: f.home},
		Exec:       f.exec,
		Clock:      f.clock,
		Tasks:      f.tasks,
		Lifetime:   context.Background(),
		Connected:  func(string) bool { return f.connected },
		RemoteRoot: func() string { return "remote-root" },
		SetStale:   func(host string, why *string) { f.stale = append(f.stale, staleCall{host, why}) },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

func writeOldShim(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n# 舊版\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func botBin(home, bot string) string {
	return filepath.Join(home, "remote-root", "bots", bot, "bin")
}

func TestNewRefusesAnyMissingDependency(t *testing.T) {
	if _, err := New(Deps{}); err == nil {
		t.Fatal("New accepted an empty Deps")
	}
	f := newFixture(t, "")
	if f.svc == nil {
		t.Fatal("a complete Deps must build a service")
	}
}

func TestRefreshHostOfTheLocalHostOrAnUnknownOrDisconnectedHostTouchesNothing(t *testing.T) {
	f := newFixture(t, seedRows)
	if r, err := f.svc.RefreshHost(context.Background(), "local"); err != nil || len(r.Updated)+len(r.Failed) != 0 {
		t.Fatalf("local host: %+v, %v", r, err)
	}
	f.svc.d.Hosts = fakeHosts{home: f.home}
	if _, err := f.svc.RefreshHost(context.Background(), "nowhere"); err == nil || err.Error() != "unknown host `nowhere`" {
		t.Fatalf("unknown host err = %v", err)
	}
	f.svc.d.Hosts = fakeHosts{fence: &ports.HostFence{HostID: "builder", Generation: 1}, home: f.home}
	f.connected = false
	if _, err := f.svc.RefreshHost(context.Background(), "builder"); err == nil || err.Error() != "host `builder` is not connected" {
		t.Fatalf("disconnected err = %v", err)
	}
	if f.exec.calls != 0 {
		t.Fatalf("nothing may be sent to a host that was skipped; calls = %d", f.exec.calls)
	}
}

func TestRefreshHostWithNoLiveBotsSendsNothing(t *testing.T) {
	f := newFixture(t, "INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-x','/test/p-x','x','t','builder','normal');\n"+
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('b-x','p-x','b-x','claude','t','t','t');\n")
	r, err := f.svc.RefreshHost(context.Background(), "builder")
	if err != nil || len(r.Updated)+len(r.Failed) != 0 {
		t.Fatalf("result = %+v, err = %v", r, err)
	}
	if f.exec.calls != 0 {
		t.Fatalf("no live bot on the host, yet %d scripts were sent", f.exec.calls)
	}
}

func TestRefreshHostRejectsAnInvalidBotIDBeforeSendingAnything(t *testing.T) {
	f := newFixture(t, "INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-b','/test/p-b','b','t','builder','normal');\n"+
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('bad id;rm','p-b','bad','claude','t','t');\n")
	if _, err := f.svc.RefreshHost(context.Background(), "builder"); err == nil || !strings.Contains(err.Error(), "invalid bot id") {
		t.Fatalf("err = %v, want invalid bot id", err)
	}
	if f.exec.calls != 0 {
		t.Fatal("an invalid bot id reached the remote shell")
	}
}

func TestRefreshHostReplacesOnlyExistingShimsOfLiveBotsOnThatHost(t *testing.T) {
	f := newFixture(t, seedRows)
	live := botBin(f.home, "b-live")
	writeOldShim(t, filepath.Join(live, "herdr"))
	writeOldShim(t, filepath.Join(live, "cargo"))
	gone := botBin(f.home, "b-gone")
	writeOldShim(t, filepath.Join(gone, "herdr"))
	other := botBin(f.home, "b-other")
	writeOldShim(t, filepath.Join(other, "herdr"))
	noDir := filepath.Join(f.home, "remote-root", "bots", "b-nodir")
	if err := os.MkdirAll(noDir, 0o755); err != nil {
		t.Fatal(err)
	}

	r, err := f.svc.RefreshHost(context.Background(), "builder")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Updated, filepath.Join(f.home, "remote-root", "bots", "b-live")+" herdr") {
		t.Fatalf("live bot's herdr not reported as updated: %v", r.Updated)
	}
	if len(r.Failed) != 0 {
		t.Fatalf("failed = %v", r.Failed)
	}
	want := map[string]string{}
	for _, sh := range herdrshim.Shims() {
		want[sh.Name] = sh.Content
	}
	for _, name := range []string{"herdr", "cargo"} {
		got, _ := os.ReadFile(filepath.Join(live, name))
		if string(got) != want[name] {
			t.Fatalf("live bot's %s was not replaced with this binary's shim", name)
		}
	}
	for _, p := range []string{filepath.Join(gone, "herdr"), filepath.Join(other, "herdr")} {
		if got, _ := os.ReadFile(p); string(got) != "#!/bin/sh\n# 舊版\n" {
			t.Fatalf("%s was touched but its bot is not a live bot on this host", p)
		}
	}
	if _, err := os.Stat(filepath.Join(noDir, "bin")); !os.IsNotExist(err) {
		t.Fatalf("a bot that never had a bin directory must not get one: %v", err)
	}
	names, _ := os.ReadDir(live)
	var got []string
	for _, e := range names {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, []string{"agm", "cargo", "herdr"}) {
		t.Fatalf("files in the live bin = %v, want the two existing shims plus agm, which is added next to an existing herdr", got)
	}
	if !slices.Contains(r.Updated, filepath.Join(f.home, "remote-root", "bots", "b-live")+" agm") {
		t.Fatalf("agm added next to herdr not reported as updated: %v", r.Updated)
	}
}

func TestRetryWaitsAreImmediateThenFiveFifteenAndSixtyMinutes(t *testing.T) {
	want := []time.Duration{0, 300 * time.Second, 900 * time.Second, 3600 * time.Second}
	if !reflect.DeepEqual(RetryWaits[:], want) {
		t.Fatalf("RetryWaits = %v, want %v", RetryWaits, want)
	}
}

func TestAFailingRefreshIsRetriedOnTheScheduleAndThenReportedStale(t *testing.T) {
	f := newFixture(t, seedRows)
	f.exec.failAll = true
	f.svc.run(context.Background(), "builder")
	if f.exec.calls != 4 {
		t.Fatalf("attempts = %d, want 4", f.exec.calls)
	}
	if !reflect.DeepEqual(f.clock.waits, []time.Duration{300 * time.Second, 900 * time.Second, 3600 * time.Second}) {
		t.Fatalf("waits = %v", f.clock.waits)
	}
	if len(f.stale) != 1 || f.stale[0].host != "builder" || f.stale[0].why == nil {
		t.Fatalf("stale = %+v, want one mark for builder", f.stale)
	}
	if why := *f.stale[0].why; !strings.Contains(why, "重試 4 次都失敗，最後一個錯誤：") || !strings.Contains(why, "ssh builder failed (exit 255)") {
		t.Fatalf("stale reason = %q", why)
	}
}

func TestARefreshThatSucceedsOnALaterAttemptClearsTheStaleMark(t *testing.T) {
	f := newFixture(t, seedRows)
	f.exec.failFirst = 1
	writeOldShim(t, filepath.Join(botBin(f.home, "b-live"), "herdr"))
	f.svc.run(context.Background(), "builder")
	if f.exec.calls != 2 {
		t.Fatalf("attempts = %d, want 2", f.exec.calls)
	}
	if !reflect.DeepEqual(f.clock.waits, []time.Duration{300 * time.Second}) {
		t.Fatalf("waits = %v, want one 5-minute wait", f.clock.waits)
	}
	if len(f.stale) != 1 || f.stale[0].why != nil {
		t.Fatalf("stale = %+v, want a single clear", f.stale)
	}
}

func TestAHostThatDisconnectsBeforeTheNextAttemptStopsWithoutMarkingStale(t *testing.T) {
	f := newFixture(t, seedRows)
	f.exec.failAll = true
	f.clock.onSleep = func() { f.connected = false }
	f.svc.run(context.Background(), "builder")
	if f.exec.calls != 1 {
		t.Fatalf("attempts = %d, want 1 before the host went away", f.exec.calls)
	}
	if len(f.stale) != 0 {
		t.Fatalf("a host that went away must not be marked stale here: %+v", f.stale)
	}
}

func TestASettledRefreshWithAFailedShimMarksTheHostStaleWithTheFileList(t *testing.T) {
	f := newFixture(t, seedRows)
	f.svc.settle(context.Background(), "builder", herdrshim.RemoteSync{Updated: []string{"/a herdr"}, Failed: []string{"/d cargo"}})
	if len(f.stale) != 1 || f.stale[0].why == nil {
		t.Fatalf("stale = %+v", f.stale)
	}
	if got, want := *f.stale[0].why, "這幾支換不動（舊檔原封不動）：[\"/d cargo\"]"; got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	var kind, payload string
	if err := f.conn.QueryRow("SELECT kind, payload_json FROM supervisor_inbox WHERE event_key = 'expert-remote-shim-stale:builder'").Scan(&kind, &payload); err != nil {
		t.Fatalf("an expert host with a stale shim must get an ops alert: %v", err)
	}
	if kind != "ops_alert" || !strings.Contains(payload, "/d cargo") {
		t.Fatalf("ops alert kind = %q payload = %s", kind, payload)
	}
}

func TestASettledRefreshWithoutFailuresClearsTheStaleMarkWithoutAlerting(t *testing.T) {
	f := newFixture(t, seedRows)
	f.svc.settle(context.Background(), "builder", herdrshim.RemoteSync{Updated: []string{"/a herdr"}})
	if len(f.stale) != 1 || f.stale[0].why != nil {
		t.Fatalf("stale = %+v, want a single clear", f.stale)
	}
}

func TestSpawnRunsTheRefreshAsANamedBackgroundTask(t *testing.T) {
	f := newFixture(t, seedRows)
	writeOldShim(t, filepath.Join(botBin(f.home, "b-live"), "herdr"))
	f.svc.Spawn(context.Background(), "builder")
	if !reflect.DeepEqual(f.tasks.names, []string{TaskName}) {
		t.Fatalf("tasks = %v, want [%s]", f.tasks.names, TaskName)
	}
	if len(f.stale) != 1 || f.stale[0].why != nil {
		t.Fatalf("stale = %+v, want a clear after a clean refresh", f.stale)
	}
}
